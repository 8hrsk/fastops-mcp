package main

import (
	"strings"
	"testing"
)

func TestCommandOptions(t *testing.T) {
	for _, in := range []CommandOptions{
		{Timeout: -1}, {Timeout: 121}, {Bytes: -1}, {Bytes: maxBytes + 1},
		{Stdin: strings.Repeat("x", 1<<20) + "x"},
		{Env: map[string]string{"a": "ok", "A": "other"}},
		{Env: map[string]string{"name=bad": "value"}},
		{Env: map[string]string{"name": "bad\x00value"}},
	} {
		if in.validate() == nil {
			t.Fatal("invalid command options accepted")
		}
		w := &workspace{}
		if _, err := w.startTask(t.Context(), Command{CommandOptions: in}); err == nil || w.jobs.next != 0 {
			t.Fatal("invalid request queued")
		}
	}
	in := CommandOptions{Timeout: 120, Bytes: maxBytes, Stdin: strings.Repeat("x", 1<<20), Env: map[string]string{"name": "a=b"}}
	if err := in.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCommandGuards(t *testing.T) {
	w := &workspace{}
	for _, script := range []string{"\n ", "x\x00y"} {
		if _, err := w.powershell(t.Context(), PowerShellCommand{Script: script, Async: true}); err == nil {
			t.Fatal("invalid script accepted")
		}
	}
	for _, key := range []string{"git_TERMINAL_prompt", "gcm_interactive"} {
		cmd := GitCommand{CommandOptions: CommandOptions{Env: map[string]string{key: "1"}}, Async: true}
		if _, err := w.git(t.Context(), cmd); err == nil {
			t.Fatal("prompt override accepted")
		}
	}
}
