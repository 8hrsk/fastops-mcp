package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Stat struct {
	Path   string `json:"path"`
	SHA256 bool   `json:"sha256,omitempty"`
}

func (w *workspace) stat(ctx context.Context, in Stat) (string, error) {
	n, e := w.local(in.Path)
	if e != nil {
		return "", e
	}
	f, e := w.root.Open(n)
	if e != nil {
		return "", e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return "", e
	}
	kind := "file"
	if st.IsDir() {
		kind = "dir"
	}
	result := fmt.Sprintf("%s %d bytes %s", kind, st.Size(), st.ModTime().UTC().Format(time.RFC3339Nano))
	if in.SHA256 {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("hash requires a regular file")
		}
		hash := sha256.New()
		for {
			if e := ctx.Err(); e != nil {
				return "", e
			}
			_, e := io.CopyN(hash, f, 1<<20)
			if e == io.EOF {
				break
			}
			if e != nil {
				return "", e
			}
		}
		result += fmt.Sprintf(" sha256=%x", hash.Sum(nil))
	}
	return result, nil
}

type Many struct {
	Bytes int      `json:"bytes,omitempty"`
	Files []Read   `json:"files,omitempty"`
	Paths []string `json:"paths,omitempty"`
	Limit int      `json:"limit,omitempty"`
}

func (w *workspace) many(ctx context.Context, in Many) (string, error) {
	if len(in.Paths) > 0 {
		if len(in.Files) > 0 || len(in.Paths) > 12 {
			return "", fmt.Errorf("use files or 1..12 paths")
		}
		for _, n := range in.Paths {
			in.Files = append(in.Files, Read{Path: n})
		}
	}
	if in.Limit < 0 || in.Limit > 2000 {
		return "", fmt.Errorf("limit must be 1..2000")
	}
	if len(in.Files) > 12 {
		return "", fmt.Errorf("maximum 12 files")
	}
	b := Batch{Bytes: in.Bytes}
	for _, f := range in.Files {
		if f.Limit == 0 {
			f.Limit = in.Limit
		}
		b.Items = append(b.Items, item{Op: "read", Bytes: f.Bytes, Offset: f.Offset, List: List{Path: f.Path, Start: f.Start, Limit: f.Limit}})
	}
	b.compact = len(in.Paths) > 0
	return w.batch(ctx, b)
}

type Diff struct {
	Path    string `json:"path,omitempty"`
	Staged  bool   `json:"staged,omitempty"`
	Summary bool   `json:"summary,omitempty"`
	Context *int   `json:"context,omitempty"`
	Bytes   int    `json:"bytes,omitempty"`
}

func (w *workspace) diff(ctx context.Context, in Diff) (string, error) {
	n, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	args := []string{"--no-pager", "--literal-pathspecs", "-c", "core.fsmonitor=false", "diff", "--relative", "--no-color", "--no-ext-diff", "--no-textconv"}
	if in.Staged {
		args = append(args, "--cached")
	}
	if in.Summary {
		args = append(args, "--stat")
	}
	if in.Context != nil {
		if *in.Context < 0 || *in.Context > 20 {
			return "", fmt.Errorf("context must be 0..20")
		}
		args = append(args, "--unified="+strconv.Itoa(*in.Context))
	}
	args = append(args, "--", n)
	return w.run(ctx, Command{Program: "git", Args: args, CommandOptions: CommandOptions{Bytes: in.Bytes}})
}

type Outline struct {
	Path  string `json:"path"`
	Start int    `json:"start,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

var pythonDecl = regexp.MustCompile(`^\s*(?:async\s+)?(?:class|def)\s+\w+`)
var jsDecl = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:async\s+)?(?:(?:class|function\*?|interface|enum|type|namespace)\s+\w+|(?:const|let|var)\s+\w+.*=>)`)
var rustDecl = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:fn|struct|trait|enum|type|impl|mod)\b`)

func (w *workspace) outline(ctx context.Context, in Outline) (string, error) {
	n, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	p, err := newPage(in.Start, in.Limit, 100)
	if err != nil {
		return "", err
	}
	data, err := w.textFile(n)
	if err != nil {
		return "", err
	}
	return w.cachedOutline(ctx, n, strings.ToLower(path.Ext(n)), data, p)
}
func renderOutline(ctx context.Context, n, ext string, data []byte, p *page) (string, error) {
	var re *regexp.Regexp
	switch ext {
	case ".go":
		if len(data) > 2<<20 {
			return "", fmt.Errorf("Go outline limited to 2 MiB")
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, n, data, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, decl := range file.Decls {
			if e := ctx.Err(); e != nil {
				return "", e
			}
			switch d := decl.(type) {
			case *ast.FuncDecl:
				end := d.Type.End()
				if d.Body != nil {
					end = d.Body.Pos()
				}
				sig := strings.Join(strings.Fields(string(data[set.PositionFor(d.Pos(), false).Offset:set.PositionFor(end, false).Offset])), " ")
				if !p.add(fmt.Sprintf("%d %s", set.PositionFor(d.Pos(), false).Line, clip(sig, 400))) {
					return p.String(), nil
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if t, ok := spec.(*ast.TypeSpec); ok {
						if !p.add(fmt.Sprintf("%d type %s", set.PositionFor(t.Pos(), false).Line, t.Name.Name)) {
							return p.String(), nil
						}
					}
				}
			}
		}
		return p.String(), nil
	case ".py", ".pyi":
		re = pythonDecl
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
		re = jsDecl
	case ".rs":
		re = rustDecl
	default:
		return "", fmt.Errorf("supported: Go, Python, JS/TS and Rust")
	}
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 8192), maxSearchSize+1)
	for line := 1; scan.Scan(); line++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if re.Match(scan.Bytes()) {
			sig, _, _ := strings.Cut(strings.TrimSpace(scan.Text()), "{")
			if !p.add(fmt.Sprintf("%d %s", line, clip(sig, 300))) {
				break
			}
		}
	}
	return p.String(), scan.Err()
}
