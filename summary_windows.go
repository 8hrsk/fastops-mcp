package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

func (w *workspace) testSummary(ctx context.Context, in Command) (string, error) {
	in.summary = true
	return w.run(ctx, in)
}

// Bound memory for both very long lines and long, repetitive logs.
func collectLines(src io.Reader, out *capture, summary bool) error {
	reader := bufio.NewReaderSize(src, 8192)
	var last string
	repeats, lines := 0, 0
	tail := capture{limit: min(out.limit/2, 2048)}
	flush := func() {
		if repeats > 0 {
			fmt.Fprintf(out, "[repeated %d more]\n", repeats)
			repeats = 0
		}
	}
	for {
		b, e := reader.ReadSlice('\n')
		if len(b) > 0 {
			lines++
			s := string(b)
			if summary {
				lower := strings.ToLower(s)
				if strings.Contains(lower, "fail") || strings.Contains(lower, "error") || strings.Contains(lower, "panic") || strings.HasPrefix(lower, "ok\t") || strings.Contains(lower, "passed") {
					out.Write(b)
				} else {
					tail.Write(b)
				}
			} else if s == last && e != bufio.ErrBufferFull {
				repeats++
			} else {
				flush()
				out.Write(b)
				last = s
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil && e != bufio.ErrBufferFull {
			return e
		}
	}
	flush()
	if summary {
		if out.total == 0 {
			io.WriteString(out, tail.String())
		} else if tail.total > 0 && strings.Contains(strings.ToLower(out.String()), "fail") {
			io.WriteString(out, "\n[context]\n")
			io.WriteString(out, tail.String())
		}
		fmt.Fprintf(out, "\n[scanned %d line chunks]", lines)
	}
	return nil
}

type Replacement struct {
	Path    string `json:"path"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
	Apply   bool   `json:"apply,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func (w *workspace) replace(ctx context.Context, in Replacement) (string, error) {
	if in.Find == "" || strings.ContainsRune(in.Replace, 0) || len(in.Replace) > maxSearchSize {
		return "", fmt.Errorf("nonempty find and UTF-8 replacement required")
	}
	n, err := w.local(in.Path)
	if err != nil {
		return "", err
	}
	w.edits.Lock()
	defer w.edits.Unlock()
	st, err := w.root.Lstat(n)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file")
	}
	data, err := w.textFile(n)
	if err != nil {
		return "", err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	count := bytes.Count(data, []byte(in.Find))
	if !in.Apply {
		return fmt.Sprintf("sha256=%s matches=%d\n- %s\n+ %s", digest, count, clip(in.Find, 512), clip(in.Replace, 512)), nil
	}
	if digest != in.SHA256 {
		return "", fmt.Errorf("missing or stale sha256; preview again")
	}
	if count == 0 || in.Find == in.Replace {
		return "unchanged", nil
	}
	if int64(len(data))+int64(count)*int64(len(in.Replace)-len(in.Find)) > maxSearchSize {
		return "", fmt.Errorf("result exceeds 8 MiB")
	}
	updated := bytes.ReplaceAll(data, []byte(in.Find), []byte(in.Replace))
	if !utf8.Valid(updated) {
		return "", fmt.Errorf("invalid UTF-8 result")
	}
	var id [12]byte
	rand.Read(id[:])
	tmp := path.Join(path.Dir(n), fmt.Sprintf(".fastops-%x.tmp", id))
	f, err := w.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer w.root.Remove(tmp)
	_, err = f.Write(updated)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	current, e := w.textFile(n)
	if e != nil || !bytes.Equal(data, current) {
		return "", fmt.Errorf("file changed while staging")
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err = w.root.Rename(tmp, n); err != nil {
		return "", err
	}
	return fmt.Sprintf("replaced %d sha256=%x", count, sha256.Sum256(updated)), nil
}
