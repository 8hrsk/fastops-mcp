package main

import (
	"os"
	"strings"
	"testing"
)

func TestTreeAndSearchRules(t *testing.T) {
	w := testWorkspace(t)
	for _, n := range []string{"src", "src/sub", "src/sub/deep", "out"} {
		if e := w.root.Mkdir(n, 0700); e != nil {
			t.Fatal(e)
		}
	}
	for n, body := range map[string]string{
		".gitignore": "/out/\n*.tmp\n**/deep/*.log\n", "src/.gitignore": "!keep.tmp\nhide.txt\n",
		"src/keep.tmp": "first\nneedle\nlast", "src/sub/no.tmp": "needle", "src/hide.txt": "needle", "out/x": "needle", "src/sub/deep/x.log": "needle", "ok.txt": "needle",
	} {
		if e := w.root.WriteFile(n, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	s, e := w.search(t.Context(), Search{Query: "needle"})
	if e != nil || s != "ok.txt:1:needle\nsrc/keep.tmp:2:needle" {
		t.Fatal(s, e)
	}
	s, e = w.searchContext(t.Context(), Search{Query: "needle", List: List{Path: "src"}})
	if e != nil || s != " 1 first\nsrc/keep.tmp:2:needle\n 3 last" {
		t.Fatal(s, e)
	}
	s, e = w.tree(t.Context(), Tree{Depth: 1})
	if e != nil || s != ".gitignore\nok.txt\nsrc/" {
		t.Fatal(s, e)
	}
	s, e = w.tree(t.Context(), Tree{Depth: 5, All: true})
	if e != nil || !strings.Contains(s, "x.log") {
		t.Fatal(s, e)
	}
}
func TestGoOutline(t *testing.T) {
	w := testWorkspace(t)
	if e := w.root.WriteFile("a.go", []byte("package a\ntype T struct{}\n// func ignored(){}\nfunc (t T) Run(\nx int) error {return nil}"), os.FileMode(0600)); e != nil {
		t.Fatal(e)
	}
	s, e := w.outline(t.Context(), Outline{Path: "a.go"})
	if e != nil || s != "2 type T\n4 func (t T) Run( x int) error" {
		t.Fatal(s, e)
	}
}
