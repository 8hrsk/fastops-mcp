package main

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
)

func detailedList(ctx context.Context, entries []fs.DirEntry, in List, p *page) (string, error) {
	if in.Sort != "" && in.Sort != "name" && in.Sort != "size" && in.Sort != "modified" {
		return "", fmt.Errorf("sort must be name, size or modified")
	}
	if in.Kind != "" && in.Kind != "file" && in.Kind != "dir" {
		return "", fmt.Errorf("kind must be file or dir")
	}
	if len(in.Fields) > 2 {
		return "", fmt.Errorf("at most two extra fields")
	}
	for _, f := range in.Fields {
		if f != "size" && f != "modified" {
			return "", fmt.Errorf("fields: size, modified")
		}
	}
	type row struct {
		name     string
		size     int64
		modified time.Time
	}
	var rows []row
	for _, d := range entries {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if ok, _ := path.Match(in.Glob, d.Name()); in.Glob != "" && !ok {
			continue
		}
		if in.Kind == "dir" && !d.IsDir() || in.Kind == "file" && !d.Type().IsRegular() {
			continue
		}
		r := row{name: d.Name()}
		if d.IsDir() {
			r.name += "/"
		}
		if in.Sort == "size" || in.Sort == "modified" || len(in.Fields) > 0 {
			st, err := d.Info()
			if err != nil {
				return "", err
			}
			r.size = st.Size()
			r.modified = st.ModTime()
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if in.Desc {
			a, b = b, a
		}
		switch in.Sort {
		case "size":
			return a.size < b.size
		case "modified":
			return a.modified.Before(b.modified)
		}
		return a.name < b.name
	})
	for _, r := range rows {
		name := r.name
		for _, f := range in.Fields {
			if f == "size" {
				name += fmt.Sprintf("\t%d", r.size)
			} else {
				name += "\t" + r.modified.UTC().Format(time.RFC3339Nano)
			}
		}
		if !p.add(name) {
			break
		}
	}
	return p.String(), nil
}

type ExecBatch struct {
	Commands []Command `json:"commands"`
	Parallel bool      `json:"parallel,omitempty"`
	Bytes    int       `json:"bytes,omitempty"`
}
type GitBatch struct {
	Commands [][]string `json:"commands"`
	Cwd      string     `json:"cwd,omitempty"`
	Bytes    int        `json:"bytes,omitempty"`
	Timeout  int        `json:"timeout,omitempty"`
}
type Summary struct {
	Cwd   string `json:"cwd,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

func (w *workspace) gitSummary(ctx context.Context, in Summary) (string, error) {
	if in.Limit == 0 {
		in.Limit = 3
	}
	if in.Limit < 1 || in.Limit > 20 {
		return "", fmt.Errorf("limit 1..20")
	}
	args := [][]string{{"status", "-sb"}, {"log", fmt.Sprintf("-%d", in.Limit), "--oneline", "--all"}}
	return runBatch(ctx, 2, 0, true, func(ctx context.Context, i, n int) (string, error) {
		return w.git(ctx, GitCommand{Args: args[i], CommandOptions: CommandOptions{Cwd: in.Cwd, Bytes: n}})
	})
}
func (w *workspace) gitBatch(ctx context.Context, in GitBatch) (string, error) {
	if in.Timeout < 0 || in.Timeout > 120 {
		return "", fmt.Errorf("timeout 1..120")
	}
	return runBatch(ctx, len(in.Commands), in.Bytes, false, func(ctx context.Context, i, n int) (string, error) {
		return w.git(ctx, GitCommand{Args: in.Commands[i], CommandOptions: CommandOptions{Cwd: in.Cwd, Timeout: in.Timeout, Bytes: n}})
	})
}
func (w *workspace) execBatch(ctx context.Context, in ExecBatch) (string, error) {
	for _, c := range in.Commands {
		if c.Program == "" {
			return "", fmt.Errorf("missing program")
		}
		if err := c.validate(); err != nil {
			return "", err
		}
	}
	return runBatch(ctx, len(in.Commands), in.Bytes, in.Parallel, func(ctx context.Context, i, n int) (string, error) {
		c := in.Commands[i]
		if c.Bytes == 0 || c.Bytes > n {
			c.Bytes = n
		}
		return w.run(ctx, c)
	})
}

// Sequential batches stop at the first error. Parallel batches are opt-in for
// independent programs, still using the workspace's global process slots.
func runBatch(ctx context.Context, count, budget int, parallel bool, run func(context.Context, int, int) (string, error)) (string, error) {
	if count < 1 || count > 8 {
		return "", fmt.Errorf("expected 1..8 commands")
	}
	if budget == 0 {
		budget = maxBytes
	}
	if budget < 256*count || budget > maxBytes {
		return "", fmt.Errorf("bytes must allow 256 per command, up to 16384 total")
	}
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	type result struct {
		text string
		err  error
	}
	items := make([]result, count)
	size := budget / count
	execute := func(i int) {
		if ctx.Err() != nil {
			items[i].err = ctx.Err()
			return
		}
		items[i].text, items[i].err = run(ctx, i, size-80)
	}
	if parallel {
		done := make(chan struct{}, count)
		for i := range items {
			go func() { execute(i); done <- struct{}{} }()
		}
		for range items {
			<-done
		}
	} else {
		for i := range items {
			execute(i)
			if items[i].err != nil {
				items = items[:i+1]
				break
			}
		}
	}
	var b strings.Builder
	failed := 0
	for i, r := range items {
		if r.err != nil {
			failed++
			r.text = "error: " + clip(r.err.Error(), 100) + "\n" + r.text
		}
		if len(r.text) > size-12 {
			r.text = clip(r.text, size-18) + "[...]"
		}
		fmt.Fprintf(&b, "#%d\n%s\n", i+1, strings.TrimRight(r.text, "\r\n"))
	}
	if failed > 0 {
		return b.String(), fmt.Errorf("%d failed, %d skipped", failed, count-len(items))
	}
	return b.String(), nil
}
