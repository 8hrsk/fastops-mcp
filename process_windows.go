package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The primary thread handle is only available to the creator. Keep it until
// the suspended process belongs to our job, without enumerating system threads.
type child struct {
	in, out *os.File
	job     windows.Handle
	done    chan struct{}
	err     error
}

func (c *child) stop() { windows.TerminateJobObject(c.job, 1) }
func (c *child) close() {
	c.stop()
	<-c.done
	c.in.Close()
	c.out.Close()
	windows.CloseHandle(c.job)
}

// Stop the callback before releasing a job handle, even if cancellation raced Wait.
func (c *child) watch(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.stop(); close(done) })
	return func() {
		if !stop() {
			<-done
		}
	}
}

func environment(vars map[string]string) *uint16 {
	if len(vars) == 0 {
		return nil
	}
	env := os.Environ()
	for key, value := range vars {
		found := false
		for i, s := range env {
			name, _, _ := strings.Cut(s, "=")
			if strings.EqualFold(name, key) {
				env[i] = key + "=" + value
				found = true
				break
			}
		}
		if !found {
			env = append(env, key+"="+value)
		}
	}
	sort.Slice(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	return &utf16.Encode([]rune(strings.Join(env, "\x00") + "\x00\x00"))[0]
}

func (w *workspace) launch(cwd, prog string, args []string, env map[string]string) (*child, error) {
	path, err := windows.UTF16PtrFromString(prog)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16FromString(windows.ComposeCommandLine(append([]string{prog}, args...)))
	if err != nil || len(line) > 32767 {
		return nil, fmt.Errorf("invalid or oversized Windows command line")
	}
	dir, err := windows.UTF16PtrFromString(cwd)
	if err != nil {
		return nil, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			windows.CloseHandle(job)
		}
	}()
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, err
	}
	stdin, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	defer func() {
		if !success {
			in.Close()
		}
	}()
	out, stdout, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	defer func() {
		if !success {
			out.Close()
		}
	}()
	handles := [2]windows.Handle{windows.Handle(stdin.Fd()), windows.Handle(stdout.Fd())}
	for _, h := range handles {
		if err = windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return nil, err
		}
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	if err = attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return nil, err
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[1]
	si.ProcThreadAttributeList = attrs.List()
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	var pi windows.ProcessInformation
	started := time.Now()
	err = windows.CreateProcess(path, &line[0], nil, nil, true, flags, environment(env), dir, &si.StartupInfo, &pi)
	w.stats.record("process_create", started, 0, err)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(pi.Thread)
	started = time.Now()
	err = windows.AssignProcessToJobObject(job, pi.Process)
	if err == nil {
		_, err = windows.ResumeThread(pi.Thread)
	}
	w.stats.record("process_attach", started, 0, err)
	if err != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Process)
		return nil, err
	}
	c := &child{in: in, out: out, job: job, done: make(chan struct{})}
	success = true
	go func() {
		defer close(c.done)
		defer windows.CloseHandle(pi.Process)
		_, e := windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		var code uint32
		if e == nil {
			e = windows.GetExitCodeProcess(pi.Process, &code)
		}
		if e == nil && code != 0 {
			e = fmt.Errorf("exit status %d", code)
		}
		c.err = e
		c.stop() // close inherited pipe ends held by any surviving descendants
	}()
	return c, nil
}
