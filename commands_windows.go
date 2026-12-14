package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

type GitCommand struct {
	CommandOptions
	Args  []string `json:"args,omitempty" jsonschema:"Git arguments without git"`
	Async bool     `json:"async,omitempty"`
}

type PowerShellCommand struct {
	CommandOptions
	Persistent bool   `json:"persistent,omitempty"`
	Reset      bool   `json:"reset,omitempty"`
	Script     string `json:"script"`
	Async      bool   `json:"async,omitempty"`
}

func (w *workspace) dispatch(ctx context.Context, cmd Command, async bool) (string, error) {
	if async {
		return w.startTask(ctx, cmd)
	}
	return w.run(ctx, cmd)
}

func (w *workspace) git(ctx context.Context, in GitCommand) (string, error) {
	if len(in.Args) == 0 {
		in.Args = []string{"status", "-sb"}
	}
	env := make(map[string]string, len(in.Env)+2)
	for key, value := range in.Env {
		if strings.EqualFold(key, "GIT_TERMINAL_PROMPT") || strings.EqualFold(key, "GCM_INTERACTIVE") {
			return "", fmt.Errorf("git manages prompt settings")
		}
		env[key] = value
	}
	env["GIT_TERMINAL_PROMPT"] = "0"
	env["GCM_INTERACTIVE"] = "never"
	in.Env = env
	return w.dispatch(ctx, Command{
		Program: "git.exe", Args: append([]string{"--no-pager"}, in.Args...),
		CommandOptions: in.CommandOptions,
	}, in.Async)
}

const shellPrelude = `$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = [Console]::OutputEncoding = $OutputEncoding = [System.Text.UTF8Encoding]::new($false)
`

func (w *workspace) powershell(ctx context.Context, in PowerShellCommand) (string, error) {
	if strings.TrimSpace(in.Script) == "" || strings.ContainsRune(in.Script, 0) {
		return "", fmt.Errorf("expected a non-empty PowerShell script without NUL")
	}
	program, err := exec.LookPath("pwsh.exe")
	if in.Reset && !in.Persistent {
		return "", fmt.Errorf("reset requires persistent=true")
	}
	if in.Persistent {
		if err != nil {
			return "", fmt.Errorf("persistent mode requires pwsh.exe: %w", err)
		}
		return w.warmShell(ctx, in, program)
	}
	if errors.Is(err, exec.ErrNotFound) {
		program, err = exec.LookPath("powershell.exe")
	}
	if err != nil {
		return "", err
	}
	return w.dispatch(ctx, Command{
		Program: program, CommandOptions: in.CommandOptions,
		Args: []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", shellPrelude + in.Script},
	}, in.Async)
}
