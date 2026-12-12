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
	"sync"
	"unicode/utf8"
)

const (
	listReadChunk  = 256
	maxListEntries = 10_000
)

type Read struct {
	Bytes  int    `json:"bytes,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Path   string `json:"path"`
	Start  int    `json:"start,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}
type List struct {
	budget int
	Path   string `json:"path,omitempty"`
	Glob   string `json:"glob,omitempty"`
	Start  int    `json:"start,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}
type Search struct {
	Context int    `json:"context,omitempty"`
	All     bool   `json:"all,omitempty"`
	Query   string `json:"query"`
	Regex   bool   `json:"regex,omitempty"`
	List
}
type item struct {
	Bytes   int    `json:"bytes,omitempty"`
	Context int    `json:"context,omitempty"`
	All     bool   `json:"all,omitempty"`
	Offset  int64  `json:"offset,omitempty"`
	Op      string `json:"op"`
	Query   string `json:"query,omitempty"`
	Regex   bool   `json:"regex,omitempty"`
	List
}
type Batch struct {
	Bytes int    `json:"bytes,omitempty"`
	Items []item `json:"items"`
}

type page struct {
	strings.Builder
	start, limit, seen, count int
	budget                    int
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
	if p.budget == 0 {
		p.budget = maxBytes
	}
	p.seen++
	if p.seen < p.start {
		return true
	}
	if p.count >= p.limit || (p.count > 0 && p.Len()+len(s)+1 > p.budget) {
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

func (w *workspace) list(ctx context.Context, in List) (string, error) {
	p, err := newPage(in.Start, in.Limit, 100)
	if err != nil {
		return "", err
	}
	p.budget = in.budget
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
	p.budget = in.budget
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
	if in.Context < 0 || in.Context > 8 {
		return "", fmt.Errorf("context must be 0..8")
	}
	err = w.walk(ctx, name, in.All, func(n string, d fs.DirEntry) error {
		if !d.Type().IsRegular() {
			return nil
		}
		if ok, _ := path.Match(in.Glob, d.Name()); in.Glob != "" && !ok {
			return nil
		}
		data, e := w.textFile(n)
		if e != nil {
			skipped++
			return nil
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 8192), maxSearchSize+1)
		next := 0
		for line := 1; sc.Scan(); line++ {
			begin := next
			if nl := bytes.IndexByte(data[begin:], '\n'); nl >= 0 {
				next = begin + nl + 1
			} else {
				next = len(data)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			b := sc.Bytes()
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
			hit := fmt.Sprintf("%s:%d:%s", n, line, s)
			if in.Context > 0 {
				hit = around(data, begin, next, line, in.Context, hit)
			}
			if !p.add(hit) {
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
	budget, e := fileBudget(b.Bytes)
	if e != nil {
		return "", e
	}
	type result struct {
		text string
		err  error
	}
	results := make([]result, len(b.Items))
	var group sync.WaitGroup
	// Bound simultaneous file work across all batches and preserve caller order.
	for i, it := range b.Items {
		select {
		case w.fileSlots <- struct{}{}:
		case <-ctx.Done():
			group.Wait()
			return "", ctx.Err()
		}
		group.Go(func() {
			defer func() { <-w.fileSlots }()
			var s string
			var err error
			it.budget = budget
			switch it.Op {
			case "read":
				size := budget
				if it.Bytes != 0 {
					size = min(it.Bytes, budget)
				}
				s, err = w.read(ctx, Read{Bytes: size, Path: it.Path, Start: it.Start, Limit: it.Limit, Offset: it.Offset})
			case "list":
				s, err = w.list(ctx, it.List)
			case "search":
				s, err = w.search(ctx, Search{Query: it.Query, Regex: it.Regex, List: it.List, Context: it.Context, All: it.All})
			default:
				err = fmt.Errorf("unknown file operation")
			}
			results[i] = result{s, err}
		})
	}
	group.Wait()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var out strings.Builder
	failed, done := 0, 0
	for i, r := range results {
		s, err := r.text, r.err
		if err != nil {
			s = "error: " + clip(err.Error(), 1024)
		}
		if i == 0 && len(s) > budget+256 {
			return "", fmt.Errorf("first result exceeds batch budget; increase bytes or reduce context")
		}
		if i > 0 && out.Len()+len(s)+10 > budget {
			fmt.Fprintf(&out, "[resume at item %d]", i+1)
			break
		}
		done++
		if err != nil {
			failed++
		}
		fmt.Fprintf(&out, "#%d\n%s\n", i+1, s)
	}
	if failed == done {
		return out.String(), fmt.Errorf("all %d returned items failed", done)
	}
	if failed > 0 {
		fmt.Fprintf(&out, "[partial: %d of %d failed]", failed, done)
	}
	return out.String(), nil
}

func around(data []byte, begin, next, line, count int, hit string) string {
	var before, after string
	for i := 1; i <= count && begin > 0; i++ {
		end := begin - 1
		begin = bytes.LastIndexByte(data[:end], '\n') + 1
		before = fmt.Sprintf(" %d %s\n", line-i, clip(strings.TrimSuffix(string(data[begin:end]), "\r"), 300)) + before
	}
	for i := 1; i <= count && next < len(data); i++ {
		end := bytes.IndexByte(data[next:], '\n')
		if end < 0 {
			end = len(data)
		} else {
			end += next
		}
		after += fmt.Sprintf("\n %d %s", line+i, clip(strings.TrimSuffix(string(data[next:end]), "\r"), 300))
		next = end + 1
	}
	return before + hit + after
}
func (w *workspace) searchContext(ctx context.Context, in Search) (string, error) {
	if in.Context == 0 {
		in.Context = 2
	}
	return w.search(ctx, in)
}
