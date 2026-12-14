package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"unicode/utf8"
)

// Keep only positions, never file contents. A changed or replaced file misses.
type checkpoint struct {
	info   os.FileInfo
	line   int
	offset int64
}
type positions struct {
	mu      sync.Mutex
	entries map[string]checkpoint
}

func (c *positions) lookup(name string, st os.FileInfo, start int) (int, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.entries[name]; ok && p.line <= start && st.Size() == p.info.Size() && st.ModTime().Equal(p.info.ModTime()) && os.SameFile(st, p.info) {
		return p.line, p.offset
	}
	return 1, 0
}
func (c *positions) save(name string, p checkpoint) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]checkpoint)
	}
	if len(c.entries) >= 128 {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[name] = p
}

func fileBudget(n int) (int, error) {
	if n == 0 {
		return maxBytes, nil
	}
	if n < 256 || n > maxBytes {
		return 0, fmt.Errorf("bytes must be 256..16384")
	}
	return n, nil
}

// Offset is an absolute byte position. Line pages keep their original 1-based contract.
func (w *workspace) read(ctx context.Context, in Read) (string, error) {
	budget, err := fileBudget(in.Bytes)
	if err != nil {
		return "", err
	}
	p, err := newPage(in.Start, in.Limit, 120)
	if err != nil {
		return "", err
	}
	if in.Offset < 0 || (in.Offset != 0 && in.Start != 0) {
		return "", fmt.Errorf("use start or a nonnegative offset, not both")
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
	line, pos := 1, in.Offset
	if pos == 0 {
		line, pos = w.positions.lookup(name, st, p.start)
	}
	if pos > st.Size() {
		return "", fmt.Errorf("offset past end of file")
	}
	if _, err = f.Seek(pos, io.SeekStart); err != nil {
		return "", err
	}
	br := bufio.NewReaderSize(f, maxBytes+4)
	var out strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw, e := br.ReadSlice('\n')
		if e != nil && e != io.EOF && e != bufio.ErrBufferFull {
			return "", e
		}
		if len(raw) == 0 {
			break
		}
		if line < p.start {
			pos += int64(len(raw))
			if e != bufio.ErrBufferFull {
				line++
			}
			continue
		}
		b := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
		if p.count == p.limit || (p.count > 0 && out.Len()+1+len(b) > budget) {
			if in.Offset == 0 {
				w.positions.save(name, checkpoint{st, line, pos})
				if in.compact {
					fmt.Fprintf(&out, "\n+%d", line)
				} else {
					fmt.Fprintf(&out, "\n[next start=%d]", line)
				}
			} else {
				fmt.Fprintf(&out, "\n[next offset=%d]", pos)
			}
			break
		}
		more := len(b) > budget
		if more {
			n := budget
			for n > 0 && n > budget-4 && !utf8.RuneStart(b[n]) {
				n--
			}
			b = b[:n]
		}
		if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
			return "", fmt.Errorf("binary, non-UTF-8 or invalid offset")
		}
		if p.count != 0 {
			out.WriteByte('\n')
		}
		out.Write(b)
		p.count++
		if more {
			fmt.Fprintf(&out, "\n[next offset=%d]", pos+int64(len(b)))
			break
		}
		pos += int64(len(raw))
		line++
	}
	if p.count == 1 && out.Len() == 0 {
		return "(blank line)", nil
	}
	return out.String(), nil
}

// Implement fs.ReadDirFS so WalkDir never falls back to ReadDir(-1).
type boundedTree struct {
	fs.FS
	ctx  context.Context
	left int
}

func (t *boundedTree) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	if strings.Count(name, "/") > 128 {
		return nil, fmt.Errorf("directory depth exceeds 128")
	}
	f, err := t.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, fmt.Errorf("not a directory: %s", name)
	}
	entries, err := readDirBounded(t.ctx, dir)
	if err != nil {
		return nil, err
	}
	t.left -= len(entries)
	if t.left < 0 {
		return nil, fmt.Errorf("traversal exceeds 100000 entries")
	}
	return entries, nil
}
func (w *workspace) treeFS(ctx context.Context) *boundedTree {
	return &boundedTree{w.root.FS(), ctx, 100000}
}

const maxSearchSize = 8 << 20

func (w *workspace) textFile(name string) ([]byte, error) {
	f, err := w.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxSearchSize {
		return nil, fmt.Errorf("expected a regular file up to 8 MiB")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSearchSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSearchSize || bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return nil, fmt.Errorf("large, binary or non-UTF-8 file")
	}
	return b, nil
}
