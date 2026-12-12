package main

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadResumesAtOutputBoundary(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	first := strings.Repeat("я", maxBytes/2-1)
	if err := root.WriteFile("тест.txt", []byte(first+"\r\nстрока 2\r\nстрока 3"), 0600); err != nil {
		t.Fatal(err)
	}
	w := workspace{root: root}
	page, err := w.read(t.Context(), Read{Path: "тест.txt"})
	if err != nil || page != first+"\n[next start=2]" {
		t.Fatalf("first page has %d bytes, err=%v", len(page), err)
	}
	page, err = w.read(t.Context(), Read{Path: "тест.txt", Start: 2})
	if err != nil || page != "строка 2\nстрока 3" {
		t.Fatalf("resumed page %q, err=%v", page, err)
	}
}

func TestCommandOutputAcrossWrites(t *testing.T) {
	c := capture{limit: 9}
	for _, chunk := range []string{"abc", "defgh", "ijk", "lm"} {
		if n, err := c.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("write %d: %v", n, err)
		}
	}
	if got := c.String(); got != "abcd\n[4 bytes omitted]\nijklm" {
		t.Fatalf("unexpected output %q", got)
	}
	c = capture{limit: 5}
	c.Write([]byte("前中後"))
	if !utf8.ValidString(c.String()) || !strings.HasSuffix(c.String(), "後") {
		t.Fatalf("invalid UTF-8 after truncation: %q", c.String())
	}
}
