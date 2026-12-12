package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOutlineCacheTracksContents(t *testing.T) {
	w := testWorkspace(t)
	write := func(name string) {
		if e := w.root.WriteFile("f.go", []byte("package f\nfunc "+name+"(){}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("One")
	for _, name := range []string{"One", "One", "Two"} {
		if name == "Two" {
			write(name)
		}
		got, e := w.outline(t.Context(), Outline{Path: "f.go"})
		if e != nil || !strings.Contains(got, name) {
			t.Fatal(got, e)
		}
	}
	m, _ := w.metrics(t.Context(), Empty{})
	if !strings.Contains(m, "outline_cache_hit 1 ") {
		t.Fatal(m)
	}
}
func TestConcurrentBatchOrderAndBudget(t *testing.T) {
	w := testWorkspace(t)
	var b Batch
	var want strings.Builder
	for i := 1; i <= 12; i++ {
		n := fmt.Sprint(i)
		if e := w.root.WriteFile(n, []byte(n), 0600); e != nil {
			t.Fatal(e)
		}
		b.Items = append(b.Items, item{Op: "read", List: List{Path: n}})
		fmt.Fprintf(&want, "#%d\n%s\n", i, n)
	}
	var g sync.WaitGroup
	for range 8 {
		g.Go(func() {
			got, e := w.batch(t.Context(), b)
			if e != nil || got != want.String() {
				t.Errorf("out of order: %q, %v", got, e)
			}
		})
	}
	g.Wait()
	if e := w.root.WriteFile("1", []byte(strings.Repeat("x", maxBytes)), 0600); e != nil {
		t.Fatal(e)
	}
	got, e := w.batch(t.Context(), b)
	if e != nil || !strings.HasSuffix(got, "[resume at item 2]") || len(got) > maxBytes+512 {
		t.Fatal(len(got), e)
	}
}
func TestJobExpiryAndShutdown(t *testing.T) {
	w := testWorkspace(t)
	w.jobs.tasks = map[uint64]*task{1: {finished: time.Now().Add(-11 * time.Minute)}}
	if _, err := w.job(t.Context(), Job{ID: 1}); err == nil {
		t.Fatal("expired job")
	}
	w.jobs.shutdown()
	if _, err := w.startTask(t.Context(), Command{Program: "git"}); err == nil {
		t.Fatal("accepted after shutdown")
	}
}
func BenchmarkList(b *testing.B) {
	w := testWorkspace(b)
	for i := range 100 {
		if e := w.root.WriteFile(fmt.Sprint(i), nil, 0600); e != nil {
			b.Fatal(e)
		}
	}
	for b.Loop() {
		if _, e := w.list(b.Context(), List{Limit: 10}); e != nil {
			b.Fatal(e)
		}
	}
}
func BenchmarkRead(b *testing.B) {
	w := testWorkspace(b)
	if e := w.root.WriteFile("f", []byte(strings.Repeat("line\n", 10000)), 0600); e != nil {
		b.Fatal(e)
	}
	for b.Loop() {
		if _, e := w.read(b.Context(), Read{Path: "f", Limit: 20}); e != nil {
			b.Fatal(e)
		}
	}
}
func BenchmarkOutlineCached(b *testing.B) {
	w := testWorkspace(b)
	if e := w.root.WriteFile("f.py", []byte(strings.Repeat("def run(): pass\n", 1000)), 0600); e != nil {
		b.Fatal(e)
	}
	for b.Loop() {
		if _, e := w.outline(b.Context(), Outline{Path: "f.py"}); e != nil {
			b.Fatal(e)
		}
	}
}
