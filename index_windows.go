package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Revalidate contents and ignore rules on each walk. Cache only offsets, never
// result text. Renames, deletes and same-timestamp rewrites need no watcher.
type hit struct{ line, begin, next, pos int }
type lookupKey struct {
	file, query [32]byte
	regex       bool
}
type codeIndex struct {
	mu      sync.Mutex
	hits    map[lookupKey][]hit
	symbols map[[32]byte]map[string]span
}

func (w *workspace) matches(ctx context.Context, data []byte, query string, re *regexp.Regexp, emit func(hit) bool) error {
	if re == nil && !bytes.Contains(data, []byte(query)) {
		return nil
	}
	idx := &w.index
	key := lookupKey{sha256.Sum256(data), sha256.Sum256([]byte(query)), re != nil}
	idx.mu.Lock()
	cached, ok := idx.hits[key]
	idx.mu.Unlock()
	if ok {
		w.stats.record("search_cache_hit", time.Now(), 0, nil)
		for _, h := range cached {
			if !emit(h) {
				return fs.SkipAll
			}
		}
		return nil
	}
	var matches []hit
	for line, begin := 1, 0; begin < len(data); line++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := len(data)
		if i := bytes.IndexByte(data[begin:], '\n'); i >= 0 {
			next = begin + i + 1
		}
		b := sourceLine(data, begin, next)
		pos := -1
		if re != nil {
			if loc := re.FindIndex(b); loc != nil {
				pos = loc[0]
			}
		} else {
			pos = bytes.Index(b, []byte(query))
		}
		if pos >= 0 {
			h := hit{line, begin, next, pos}
			if !emit(h) {
				return fs.SkipAll
			}
			if len(matches) <= 128 {
				matches = append(matches, h)
			}
		}
		begin = next
	}
	if len(matches) <= 128 {
		idx.mu.Lock()
		if idx.hits == nil {
			idx.hits = make(map[lookupKey][]hit)
		}
		if len(idx.hits) >= 512 {
			for k := range idx.hits {
				delete(idx.hits, k)
				break
			}
		}
		idx.hits[key] = matches
		idx.mu.Unlock()
	}
	return nil
}
func sourceLine(data []byte, start, end int) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(data[start:end], []byte("\n")), []byte("\r"))
}

type Symbol struct {
	Path   string `json:"path"`
	Symbol string `json:"symbol"`
}
type span struct{ start, end, line int }

func receiver(x ast.Expr) string {
	switch v := x.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return receiver(v.X)
	case *ast.IndexExpr:
		return receiver(v.X)
	case *ast.IndexListExpr:
		return receiver(v.X)
	case *ast.ParenExpr:
		return receiver(v.X)
	}
	return ""
}
func (idx *codeIndex) declarations(n string, data []byte) (map[string]span, error) {
	key := sha256.Sum256(data)
	idx.mu.Lock()
	prev := idx.symbols[key]
	idx.mu.Unlock()
	if prev != nil {
		return prev, nil
	}
	fs := token.NewFileSet()
	f, e := parser.ParseFile(fs, n, data, parser.SkipObjectResolution|parser.ParseComments)
	if e != nil {
		return nil, e
	}
	m := map[string]span{}
	add := func(name string, node ast.Node, doc *ast.CommentGroup) {
		start := node.Pos()
		if doc != nil {
			start = doc.Pos()
		}
		p := fs.PositionFor(start, false)
		if _, ok := m[name]; ok {
			m[name] = span{}
			return
		}
		m[name] = span{p.Offset, fs.PositionFor(node.End(), false).Offset, p.Line}
	}
	for _, decl := range f.Decls {
		switch v := decl.(type) {
		case *ast.FuncDecl:
			name := v.Name.Name
			if v.Recv != nil {
				name = receiver(v.Recv.List[0].Type) + "." + name
			}
			add(name, v, v.Doc)
		case *ast.GenDecl:
			for _, spec := range v.Specs {
				if t, ok := spec.(*ast.TypeSpec); ok {
					if len(v.Specs) == 1 {
						add(t.Name.Name, v, v.Doc)
					} else {
						add(t.Name.Name, t, t.Doc)
					}
				}
			}
		}
	}
	if len(m) <= 512 && len(data) <= 256<<10 {
		idx.mu.Lock()
		if idx.symbols == nil {
			idx.symbols = make(map[[32]byte]map[string]span)
		}
		if len(idx.symbols) >= 32 {
			for k := range idx.symbols {
				delete(idx.symbols, k)
				break
			}
		}
		idx.symbols[key] = m
		idx.mu.Unlock()
	}
	return m, nil
}
func (w *workspace) symbol(ctx context.Context, in Symbol) (string, error) {
	n, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	data, err := w.textFile(n)
	if err != nil {
		return "", err
	}
	if len(data) > 2<<20 {
		return "", fmt.Errorf("read_symbol supports files up to 2 MiB")
	}
	var index map[string]span
	switch strings.ToLower(path.Ext(n)) {
	case ".go":
		index, err = w.index.declarations(n, data)
	case ".py", ".pyi":
		index = pythonSymbols(data)
	default:
		return "", fmt.Errorf("read_symbol supports Go and Python")
	}
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	p, ok := index[in.Symbol]
	if !ok || p.end == 0 {
		return "", fmt.Errorf("missing or ambiguous symbol; use Name or Type.Method")
	}
	if p.end-p.start > maxBytes {
		return "", fmt.Errorf("symbol exceeds 16 KiB; use read start=%d", p.line)
	}
	return string(data[p.start:p.end]), nil
}

// Indentation-based, like outline. No interpreter or source execution.
var pyName = regexp.MustCompile(`^([ \t]*)(?:async\s+)?(?:class|def)\s+([^\s(:\[]+)`)

func pythonSymbols(data []byte) map[string]span {
	result := make(map[string]span)
	type frame struct {
		name   string
		indent int
		loc    span
	}
	var stack []frame
	finish := func(end int) {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f.loc.end = f.loc.start + len(bytes.TrimRight(data[f.loc.start:end], "\r\n"))
		if _, ok := result[f.name]; ok {
			f.loc = span{}
		}
		result[f.name] = f.loc
	}
	for start, line := 0, 1; start < len(data); line++ {
		end := len(data)
		if i := bytes.IndexByte(data[start:], '\n'); i >= 0 {
			end = start + i + 1
		}
		b := sourceLine(data, start, end)
		trimmed := bytes.TrimLeft(b, " \t")
		indent := len(b) - len(trimmed)
		if len(trimmed) > 0 && trimmed[0] != '#' {
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				finish(start)
			}
			if m := pyName.FindSubmatch(b); m != nil && len(stack) < 2 {
				name := string(m[2])
				if len(stack) > 0 {
					name = stack[0].name + "." + name
				}
				stack = append(stack, frame{name, indent, span{start, 0, line}})
			}
		}
		start = end
	}
	for len(stack) > 0 {
		finish(len(data))
	}
	return result
}
