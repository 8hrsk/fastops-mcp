package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Command struct {
	CommandOptions
	Compact bool `json:"compact,omitempty"`
	summary bool
	Program string   `json:"program"`
	Args    []string `json:"args,omitempty"`
}

type CommandOptions struct {
	Cwd     string            `json:"cwd,omitempty" jsonschema:"Directory within workspace"`
	Timeout int               `json:"timeout,omitempty" jsonschema:"Seconds 1..120 (default 30)"`
	Bytes   int               `json:"bytes,omitempty" jsonschema:"Output bytes 1..16384 (default 8192)"`
	Stdin   string            `json:"stdin,omitempty" jsonschema:"Exact UTF-8 input up to 1 MiB"`
	Env     map[string]string `json:"env,omitempty" jsonschema:"Environment overrides for this process only"`
}

func (in CommandOptions) validate() error {
	if in.Timeout < 0 || in.Timeout > 120 || in.Bytes < 0 || in.Bytes > maxBytes {
		return fmt.Errorf("timeout 1..120 seconds, bytes 1..16384")
	}
	if len(in.Stdin) > 1<<20 {
		return fmt.Errorf("stdin exceeds 1 MiB")
	}
	seen := make(map[string]bool, len(in.Env))
	for key, value := range in.Env {
		k := strings.ToUpper(key)
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) || seen[k] {
			return fmt.Errorf("invalid or duplicate environment variable")
		}
		seen[k] = true
	}
	return nil
}

// stdout and stderr share a single pipe.
type capture struct {
	head, tail   []byte
	total, limit int
}

func (c *capture) Write(b []byte) (int, error) {
	n := len(b)
	c.total += n
	first := min(n, c.limit/2-len(c.head))
	c.head = append(c.head, b[:first]...)
	b = b[first:]
	left := c.limit - c.limit/2
	if len(b) >= left {
		c.tail = append(c.tail[:0], b[len(b)-left:]...)
	} else {
		if overflow := len(c.tail) + len(b) - left; overflow > 0 {
			c.tail = c.tail[:copy(c.tail, c.tail[overflow:])]
		}
		c.tail = append(c.tail, b...)
	}
	return n, nil
}
func (c *capture) String() string {
	gap := ""
	if c.total > c.limit {
		gap = fmt.Sprintf("\n[%d bytes omitted]\n", c.total-c.limit)
	}
	return strings.ToValidUTF8(string(c.head)+gap+string(c.tail), "�")
}

func (w *workspace) directory(name string) (string, error) {
	dir, err := w.local(name)
	if err != nil {
		return "", err
	}
	st, err := w.root.Stat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("cwd must be a directory")
	}
	return filepath.Join(w.root.Name(), dir), nil
}

func (w *workspace) run(ctx context.Context, in Command) (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	if in.Timeout == 0 {
		in.Timeout = 30
	}
	if in.Bytes == 0 {
		in.Bytes = 8192
	}
	cwd, err := w.directory(in.Cwd)
	if err != nil {
		return "", err
	}
	prog := in.Program
	if !filepath.IsAbs(prog) && strings.ContainsAny(prog, `\/`) {
		prog = filepath.Join(cwd, prog)
	}
	prog, err = exec.LookPath(prog)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(filepath.Ext(prog), ".exe") {
		return "", fmt.Errorf("expected a Windows .exe")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(in.Timeout)*time.Second)
	defer cancel()
	queued := time.Now()
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	w.stats.record("process_queue", queued, 0, nil)
	if err = ctx.Err(); err != nil {
		return "", err
	}
	c, err := w.launch(cwd, prog, in.Args, in.Env)
	if err != nil {
		return "", err
	}
	defer c.close()
	defer c.watch(ctx)()
	started := time.Now()
	written := make(chan error, 1)
	go func() {
		_, e := io.WriteString(c.in, in.Stdin)
		c.in.Close()
		written <- e
	}()
	out := &capture{limit: in.Bytes}
	if in.Compact || in.summary {
		err = collectLines(c.out, out, in.summary)
	} else {
		_, err = io.Copy(out, c.out)
	}
	if err != nil {
		c.stop()
	}
	<-c.done
	inputErr := <-written
	if ctx.Err() != nil {
		err = ctx.Err()
	} else if c.err != nil {
		err = c.err
	} else if err == nil {
		err = inputErr
	}
	w.stats.record("process_run", started, out.total, err)
	if err == nil && out.total == 0 {
		return "ok", nil
	}
	return out.String(), err
}
