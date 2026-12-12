//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	listReadChunk  = 256
	maxListEntries = 10_000
)

type Read struct {
	Path  string `json:"path"`
	Start int    `json:"start,omitempty"`
	Limit int    `json:"limit,omitempty"`
}
type List struct {
	Path  string `json:"path,omitempty"`
	Glob  string `json:"glob,omitempty"`
	Start int    `json:"start,omitempty"`
	Limit int    `json:"limit,omitempty"`
}
type Search struct {
	Query string `json:"query"`
	Regex bool   `json:"regex,omitempty"`
	List
}
type item struct {
	Op    string `json:"op"`
	Query string `json:"query,omitempty"`
	Regex bool   `json:"regex,omitempty"`
	List
}
type Batch struct {
	Items []item `json:"items"`
}

type page struct {
	strings.Builder
	start, limit, seen, count int
}

func newPage(start, limit, def int) (*page, error) {
	if start < 0 || limit < 0 || limit > 2000 {
		return nil, fmt.Errorf("positive start and limit required, max limit 2000")
	}
	if start == 0 {
		start = 1
	}
	if limit == 0 {
		limit = def
	}
	return &page{start: start, limit: limit}, nil
}

func (p *page) add(s string) bool {
	p.seen++
	if p.seen < p.start {
		return true
	}
	if p.count >= p.limit || (p.count > 0 && p.Len()+len(s)+1 > maxBytes) {
		fmt.Fprintf(p, "\n[next start=%d]", p.seen)
		return false
	}
	if p.count > 0 {
		p.WriteByte('\n')
	}
	if len(s) > maxBytes {
		s = clip(s, maxBytes-32) + " [line truncated]"
	}
	p.WriteString(s)
	p.count++
	return true
}

type dirReader interface {
	ReadDir(int) ([]fs.DirEntry, error)
}

func readDirBounded(ctx context.Context, dir dirReader) ([]fs.DirEntry, error) {
	entries := make([]fs.DirEntry, 0, listReadChunk)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := maxListEntries - len(entries)
		chunk, err := dir.ReadDir(min(listReadChunk, remaining+1))
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if len(chunk) > remaining {
			return nil, fmt.Errorf("directory exceeds %d-entry limit", maxListEntries)
		}
		entries = append(entries, chunk...)
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].Name() < entries[j].Name()
			})
			return entries, nil
		}
		if len(chunk) == 0 {
			return nil, io.ErrNoProgress
		}
	}
}

func (w *workspace) read(ctx context.Context, in Read) (string, error) {
	p, err := newPage(in.Start, in.Limit, 120)
	if err != nil {
		return "", err
	}
	name, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	f, err := w.root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file")
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 8192), 8<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line := scanner.Bytes()
		if !utf8.Valid(line) || bytes.IndexByte(line, 0) >= 0 {
			return "", fmt.Errorf("binary or non-UTF-8 file")
		}
		if !p.add(string(line)) {
			break
		}
	}
	if p.count == 1 && p.Len() == 0 {
		return "(blank line)", scanner.Err()
	}
	return p.String(), scanner.Err()
}

func (w *workspace) list(ctx context.Context, in List) (string, error) {
	p, err := newPage(in.Start, in.Limit, 100)
	if err != nil {
		return "", err
	}
	name, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	if _, err = path.Match(in.Glob, ""); err != nil {
		return "", err
	}
	dir, err := w.root.Open(name)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	entries, err := readDirBounded(ctx, dir)
	if err != nil {
		return "", err
	}
	for _, d := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n := d.Name()
		if ok, _ := path.Match(in.Glob, n); in.Glob != "" && !ok {
			continue
		}
		if d.IsDir() {
			n += "/"
		}
		if !p.add(n) {
			break
		}
	}
	return p.String(), nil
}

func (w *workspace) search(ctx context.Context, in Search) (string, error) {
	if len(in.Query) == 0 || len(in.Query) > 2048 {
		return "", fmt.Errorf("query must be 1..2048 bytes")
	}
	p, err := newPage(in.Start, in.Limit, 40)
	if err != nil {
		return "", err
	}
	name, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	if _, err = path.Match(in.Glob, ""); err != nil {
		return "", err
	}
	var re *regexp.Regexp
	if in.Regex {
		re, err = regexp.Compile(in.Query)
		if err != nil {
			return "", err
		}
	}
	skipped := 0
	tree := w.root.FS()
	err = fs.WalkDir(tree, name, func(n string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if n == name {
				return walkErr
			}
			skipped++
			return nil
		}
		if d.IsDir() {
			if n != name && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == ".venv") {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if ok, _ := path.Match(in.Glob, d.Name()); in.Glob != "" && !ok {
			return nil
		}
		st, e := d.Info()
		if e != nil || st.Size() > 8<<20 {
			skipped++
			return nil
		}
		f, e := w.root.Open(n)
		if e != nil {
			if n == name {
				return e
			}
			skipped++
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 8192), (8<<20)+1)
		for line := 1; sc.Scan(); line++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			b := sc.Bytes()
			if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
				skipped++
				break
			}
			var pos int
			if re != nil {
				loc := re.FindIndex(b)
				if loc == nil {
					continue
				}
				pos = loc[0]
			} else {
				pos = bytes.Index(b, []byte(in.Query))
				if pos < 0 {
					continue
				}
			}
			s := string(b)
			if len(s) > 400 {
				start := max(0, pos-120)
				for start > 0 && start < len(s) && !utf8.RuneStart(s[start]) {
					start--
				}
				s = s[start:]
				if start > 0 {
					s = "…" + s
				}
				if len(s) > 400 {
					s = clip(s, 400) + "…"
				}
			}
			if !p.add(fmt.Sprintf("%s:%d:%s", n, line, s)) {
				return fs.SkipAll
			}
		}
		if sc.Err() != nil {
			skipped++
		}
		return nil
	})
	if skipped != 0 {
		fmt.Fprintf(p, "\n[skipped %d unreadable, binary or large files]", skipped)
	}
	return p.String(), err
}

func (w *workspace) batch(ctx context.Context, b Batch) (string, error) {
	if len(b.Items) < 1 || len(b.Items) > 12 {
		return "", fmt.Errorf("expected 1..12 items")
	}
	var out strings.Builder
	for i, it := range b.Items {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var s string
		var err error
		switch it.Op {
		case "read":
			s, err = w.read(ctx, Read{it.Path, it.Start, it.Limit})
		case "list":
			s, err = w.list(ctx, it.List)
		case "search":
			s, err = w.search(ctx, Search{it.Query, it.Regex, it.List})
		default:
			err = fmt.Errorf("unknown file operation")
		}
		if err != nil {
			s = "error: " + err.Error()
		}
		if i > 0 && out.Len()+len(s)+10 > maxBytes {
			fmt.Fprintf(&out, "[resume at item %d]", i+1)
			break
		}
		fmt.Fprintf(&out, "#%d\n%s\n", i+1, s)
	}
	return out.String(), nil
}
