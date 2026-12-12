package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

type ignoreRule struct {
	base, pattern              string
	negated, dirOnly, anchored bool
}

// Wildcards inside a segment follow path.Match. A standalone ** consumes
// zero or more path segments. Retain the last wildcard for linear backtracking.
func matchPath(pattern, name string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := path.Match(pattern, name)
		return ok
	}
	pats, names := strings.Split(pattern, "/"), strings.Split(name, "/")
	i, j, star, retry := 0, 0, -1, 0
	for j < len(names) {
		if i < len(pats) {
			if pats[i] == "**" {
				star, retry = i, j
				i++
				continue
			}
			if ok, _ := path.Match(pats[i], names[j]); ok {
				i++
				j++
				continue
			}
		}
		if star < 0 {
			return false
		}
		retry++
		j = retry
		i = star + 1
	}
	return i == len(pats)
}

func (w *workspace) rulesFor(dir string, parent []ignoreRule) ([]ignoreRule, error) {
	f, err := w.root.Open(path.Join(dir, ".gitignore"))
	if os.IsNotExist(err) {
		return parent, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const capBytes = 128 << 10
	data, err := io.ReadAll(io.LimitReader(f, capBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > capBytes {
		return nil, fmt.Errorf(".gitignore in %s exceeds 128 KiB", dir)
	}
	for line := range strings.SplitSeq(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line = strings.TrimRight(line, "\r ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pat, neg := strings.CutPrefix(line, "!")
		pat, folder := strings.CutSuffix(pat, "/")
		anchored := strings.Contains(pat, "/")
		pat = strings.TrimPrefix(pat, "/")
		if pat == "" {
			continue
		}
		if len(parent) >= 2048 {
			return nil, fmt.Errorf("more than 2048 active ignore rules")
		}
		parent = append(parent, ignoreRule{dir, pat, neg, folder, anchored})
	}
	return parent, nil
}
func ignored(rules []ignoreRule, n string, d fs.DirEntry) bool {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if r.dirOnly && !d.IsDir() {
			continue
		}
		target := d.Name()
		if r.anchored {
			target = strings.TrimPrefix(n, r.base+"/")
		}
		if matchPath(r.pattern, target) {
			return !r.negated
		}
	}
	return false
}

func (w *workspace) walk(ctx context.Context, root string, all bool, visit func(string, fs.DirEntry) error) error {
	// Use WalkDir's sorted depth-first order to retain only active ancestors.
	scopes := map[string][]ignoreRule{}
	if !all && root != "." {
		dir := "."
		for _, part := range strings.Split(root, "/") {
			rules, err := w.rulesFor(dir, scopes[path.Dir(dir)])
			if err != nil {
				return err
			}
			scopes[dir] = rules
			dir = path.Join(dir, part)
		}
	}
	return fs.WalkDir(w.treeFS(ctx), root, func(n string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		parent := path.Dir(n)
		rules := scopes[parent]
		if n != root {
			if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == ".venv") {
				return fs.SkipDir
			}
			if !all && ignored(rules, n, d) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if e := visit(n, d); e != nil {
			return e
		}
		if !all && d.IsDir() {
			for k := range scopes {
				if k != "." && !strings.HasPrefix(n+"/", k+"/") {
					delete(scopes, k)
				}
			}
			child, e := w.rulesFor(n, rules)
			if e != nil {
				return e
			}
			scopes[n] = child
		}
		return nil
	})
}

type Tree struct {
	Path  string `json:"path,omitempty"`
	Depth int    `json:"depth,omitempty"`
	Start int    `json:"start,omitempty"`
	Limit int    `json:"limit,omitempty"`
	All   bool   `json:"all,omitempty"`
}

func (w *workspace) tree(ctx context.Context, in Tree) (string, error) {
	root, e := w.local(in.Path)
	if e != nil {
		return "", e
	}
	p, e := newPage(in.Start, in.Limit, 150)
	if e != nil {
		return "", e
	}
	if in.Depth == 0 {
		in.Depth = 3
	}
	if in.Depth < 1 || in.Depth > 32 {
		return "", fmt.Errorf("depth must be 1..32")
	}
	e = w.walk(ctx, root, in.All, func(n string, d fs.DirEntry) error {
		if n == root {
			return nil
		}
		level := strings.Count(strings.TrimPrefix(n, root+"/"), "/") + 1
		label := strings.Repeat("  ", level-1) + d.Name()
		if d.IsDir() {
			label += "/"
		}
		if !p.add(label) {
			return fs.SkipAll
		}
		if d.IsDir() && level >= in.Depth {
			return fs.SkipDir
		}
		return nil
	})
	return p.String(), e
}
