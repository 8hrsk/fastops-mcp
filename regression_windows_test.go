package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func testWorkspace(t testing.TB) *workspace {
	t.Helper()
	r, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return &workspace{root: r, slots: make(chan struct{}, 4)}
}
func TestWalkBoundsNestedDirectories(t *testing.T) {
	m := fstest.MapFS{}
	for i := 0; i <= maxListEntries; i++ {
		m[fmt.Sprintf("sub/%05d", i)] = &fstest.MapFile{}
	}
	tree := &boundedTree{m, context.Background(), 100000}
	seen := 0
	err := fs.WalkDir(tree, ".", func(n string, d fs.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			seen++
		}
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "10000-entry") || seen != 0 {
		t.Fatalf("%v seen=%d", err, seen)
	}
}
func TestContinuationInvalidation(t *testing.T) {
	w := testWorkspace(t)
	for _, prefix := range []string{"a", "длиннее"} {
		if err := w.root.WriteFile("f", []byte(prefix+"\r\nsecond\nthird"), 0600); err != nil {
			t.Fatal(err)
		}
		if prefix == "a" {
			if _, err := w.read(t.Context(), Read{Path: "f", Limit: 1}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got, e := w.read(t.Context(), Read{Path: "f", Start: 2}); e != nil || got != "second\nthird" {
			t.Fatal(got, e)
		}
	}
}
func TestLongLineAcrossPages(t *testing.T) {
	w := testWorkspace(t)
	want := strings.Repeat("😀я", 1500000)
	if e := w.root.WriteFile("f", []byte(want+"\r\nok"), 0600); e != nil {
		t.Fatal(e)
	}
	var got strings.Builder
	var offset int64
	for {
		s, e := w.read(t.Context(), Read{Path: "f", Offset: offset})
		if e != nil {
			t.Fatal(e)
		}
		part, rest, more := strings.Cut(s, "\n[next offset=")
		got.WriteString(part)
		if !more {
			break
		}
		prev := offset
		if _, e = fmt.Sscanf(rest, "%d]", &offset); e != nil || offset <= prev {
			t.Fatal(offset, e)
		}
	}
	if got.String() != want+"\nok" {
		t.Fatal("data lost")
	}
	if _, err := w.read(t.Context(), Read{Path: "f", Offset: 1}); err == nil {
		t.Fatal("invalid offset accepted")
	}
}
