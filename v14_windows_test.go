package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWarmShell(t *testing.T) {
	if _, err := exec.LookPath("pwsh.exe"); err != nil {
		t.Skip(err)
	}
	w := testWorkspace(t)
	defer w.shell.shutdown()
	call := func(script string) string {
		out, e := w.powershell(t.Context(), PowerShellCommand{Script: script, Persistent: true, CommandOptions: CommandOptions{Timeout: 12}})
		if e != nil {
			t.Fatalf("%v: %s", e, out)
		}
		return strings.TrimSpace(out)
	}
	pid := call("$env:FASTOPS_SENTINEL='x';$global:sentinel=123; $PID")
	if got := call("if ($env:FASTOPS_SENTINEL -or $global:sentinel) {throw 'leak'}; $PID"); got != pid {
		t.Fatalf("pid %q vs %q", got, pid)
	}
	if got := call("1..3 | Where-Object { $_ -gt 2 } | ForEach-Object { \"тест $_\" }"); got != "тест 3" {
		t.Fatal(got)
	}
	got := call("(Get-Location).Path")
	a, _ := os.Stat(got)
	b, _ := w.root.Stat(".")
	if !os.SameFile(a, b) {
		t.Fatalf("cwd %q want %q", got, w.root.Name())
	}
	for _, script := range []string{"Start-Sleep 5", "throw 'bad'", "exit 7", "git rev-parse --verify missing-ref-here"} {
		timeout := 15
		if script == "Start-Sleep 5" {
			timeout = 1
		}
		if out, e := w.powershell(t.Context(), PowerShellCommand{Script: script, Persistent: true, CommandOptions: CommandOptions{Timeout: timeout}}); e == nil {
			t.Fatal(script, out)
		} else if timeout == 1 && e != context.DeadlineExceeded {
			t.Fatal(e)
		}
	}
	if got := call("$PID"); got == pid {
		t.Fatal("worker not replaced")
	}
}

func TestV14Batches(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		text, err := runBatch(t.Context(), 3, 0, parallel, func(ctx context.Context, i, n int) (string, error) {
			if i == 1 {
				return "", fmt.Errorf("failed")
			}
			return fmt.Sprint(i), nil
		})
		if err == nil || !strings.HasPrefix(text, "#1\n0\n#2\nerror: failed") || strings.Contains(text, "#3") != parallel {
			t.Fatal(parallel, text, err)
		}
	}
	for _, n := range []int{0, 9} {
		if _, e := runBatch(t.Context(), n, 0, false, nil); e == nil {
			t.Fatal("bad count", n)
		}
	}
}
func TestV14ListAndPages(t *testing.T) {
	w := testWorkspace(t)
	for n, data := range map[string]string{"a": "1", "b": "123", "c": "123", "x": "1\n2"} {
		if err := w.root.WriteFile(n, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, e := w.list(t.Context(), List{Sort: "size", Kind: "file", Desc: true, Fields: []string{"size"}, Limit: 2})
	if e != nil || got != "b\t3\nc\t3\n[next start=3]" {
		t.Fatal(e, got)
	}
	if _, e := w.list(t.Context(), List{Sort: "invalid"}); e == nil {
		t.Fatal("bad sort accepted")
	}
	got, e = w.many(t.Context(), Many{Paths: []string{"x"}, Limit: 1})
	if e != nil || got != "#1\n1\n+2\n" {
		t.Fatal(e, got)
	}
	if _, e := w.many(t.Context(), Many{Paths: []string{"x"}, Files: []Read{{Path: "x"}}}); e == nil {
		t.Fatal("ambiguous request")
	}
}

func TestV14IndexInvalidation(t *testing.T) {
	w := testWorkspace(t)
	fixed := time.Unix(1600000000, 0)
	for _, value := range []string{"One", "One", "Two"} {
		data := "package p\ntype T[A any] struct{}\nfunc (t *T[A]) Name()string{return \"" + value + "\"}"
		if err := w.root.WriteFile("f.go", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(w.root.Name(), "f.go"), fixed, fixed); err != nil {
			t.Fatal(err)
		}
		text, e := w.symbol(t.Context(), Symbol{Path: "f.go", Symbol: "T.Name"})
		if e != nil || !strings.Contains(text, value) {
			t.Fatal(text, e)
		}
		text, e = w.search(t.Context(), Search{Query: "One|Two", Regex: true, List: List{Glob: "*.go"}})
		if e != nil || !strings.Contains(text, value) {
			t.Fatal(text, e)
		}
	}
	m, _ := w.metrics(t.Context(), Empty{})
	if !strings.Contains(m, "search_cache_hit 1 ") {
		t.Fatal(m)
	}
	if err := w.root.Remove("f.go"); err != nil {
		t.Fatal(err)
	}
	if text, e := w.search(t.Context(), Search{Query: "One|Two", Regex: true}); e != nil || text != "" {
		t.Fatal(text, e)
	}
}
func TestV14ReplaceGuards(t *testing.T) {
	w := testWorkspace(t)
	data := []byte("original")
	if err := w.root.WriteFile("f", data, 0600); err != nil {
		t.Fatal(err)
	}
	in := Replacement{Path: "f", Apply: true, Find: "original", Replace: "new"}
	if _, err := w.replace(t.Context(), in); err == nil {
		t.Fatal("missing digest")
	}
	in.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.replace(ctx, in); err == nil {
		t.Fatal("canceled write")
	}
	if got, err := w.root.ReadFile("f"); err != nil || string(got) != "original" {
		t.Fatal(string(got), err)
	}
	in.Path = "../other"
	if _, err := w.replace(t.Context(), in); err == nil {
		t.Fatal("outside workspace")
	}
}
func TestV14Logs(t *testing.T) {
	out := &capture{limit: 256}
	if e := collectLines(strings.NewReader(strings.Repeat("a\n", 10000)+"b\n"), out, false); e != nil || out.String() != "a\n[repeated 9999 more]\nb\n" {
		t.Fatal(out.String(), e)
	}
	out = &capture{limit: 256}
	if e := collectLines(strings.NewReader(strings.Repeat("info\n", 10000)+"FAIL test\n"), out, true); e != nil || !strings.Contains(out.String(), "FAIL test") {
		t.Fatal(out.String(), e)
	}
}
func BenchmarkSearchCached(b *testing.B) {
	w := testWorkspace(b)
	if e := w.root.WriteFile("f", []byte(strings.Repeat("no match\n", 10000)+"found"), 0600); e != nil {
		b.Fatal(e)
	}
	for b.Loop() {
		if _, e := w.search(b.Context(), Search{Query: "fou.nd|found", Regex: true}); e != nil {
			b.Fatal(e)
		}
	}
}
