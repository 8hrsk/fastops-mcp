package main

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Command struct {
	CommandOptions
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

// os/exec serializes writes when stdout and stderr share this same writer.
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

// Attach before the first instruction runs, so a timeout also stops descendants.
func attachAndResume(job windows.Handle, pid uint32) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)
	if err = windows.AssignProcessToJobObject(job, proc); err != nil {
		return err
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var t windows.ThreadEntry32
	t.Size = uint32(unsafe.Sizeof(t))
	for err = windows.Thread32First(snap, &t); err == nil; err = windows.Thread32Next(snap, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		h, e := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, t.ThreadID)
		if e != nil {
			return e
		}
		defer windows.CloseHandle(h)
		_, e = windows.ResumeThread(h)
		return e
	}
	return fmt.Errorf("cannot resume process: %w", err)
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
	dir, err := w.local(in.Cwd)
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
	cwd := filepath.Join(w.root.Name(), dir)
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
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(job)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return "", err
	}
	c := exec.CommandContext(ctx, prog, in.Args...)
	c.Dir = cwd
	if in.Stdin != "" {
		c.Stdin = strings.NewReader(in.Stdin)
	}
	if len(in.Env) > 0 {
		// os/exec keeps the last value for each case-insensitive Windows key.
		c.Env = c.Environ()
		for key, value := range in.Env {
			c.Env = append(c.Env, key+"="+value)
		}
	}
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW}
	out := &capture{limit: in.Bytes}
	c.Stdout = out
	c.Stderr = out
	c.Cancel = func() error { return windows.TerminateJobObject(job, 1) }
	c.WaitDelay = 2 * time.Second
	if err = c.Start(); err != nil {
		return "", err
	}
	if err = attachAndResume(job, uint32(c.Process.Pid)); err != nil {
		c.Process.Kill()
		c.Wait()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	err = c.Wait()
	if ctx.Err() != nil {
		return out.String(), ctx.Err()
	}
	if err != nil {
		return out.String(), err
	}
	if out.total == 0 {
		return "ok", nil
	}
	return out.String(), nil
}
