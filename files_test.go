//go:build windows

package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

type fakeDirEntry string

func (e fakeDirEntry) Name() string             { return string(e) }
func (fakeDirEntry) IsDir() bool                { return false }
func (fakeDirEntry) Type() fs.FileMode          { return 0 }
func (fakeDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("unused") }

type fakeDirReader struct {
	entries   []fs.DirEntry
	position  int
	requests  []int
	afterRead func()
}

func (d *fakeDirReader) ReadDir(n int) ([]fs.DirEntry, error) {
	d.requests = append(d.requests, n)
	if d.position == len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.position+n, len(d.entries))
	chunk := append([]fs.DirEntry(nil), d.entries[d.position:end]...)
	d.position = end
	if d.afterRead != nil {
		d.afterRead()
		d.afterRead = nil
	}
	if d.position == len(d.entries) {
		return chunk, io.EOF
	}
	return chunk, nil
}

func TestReadDirBoundedSortsChunks(t *testing.T) {
	dir := &fakeDirReader{entries: []fs.DirEntry{
		fakeDirEntry("charlie"), fakeDirEntry("alpha"), fakeDirEntry("bravo"),
	}}
	entries, err := readDirBounded(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	if want := []string{"alpha", "bravo", "charlie"}; !slices.Equal(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
}

func TestReadDirBoundedRejectsEntryOverBudget(t *testing.T) {
	entries := make([]fs.DirEntry, maxListEntries+1)
	for i := range entries {
		entries[i] = fakeDirEntry("entry")
	}
	dir := &fakeDirReader{entries: entries}
	got, err := readDirBounded(context.Background(), dir)
	if got != nil || err == nil || !strings.Contains(err.Error(), "10000-entry limit") {
		t.Fatalf("entries = %v, error = %v", got, err)
	}
	if dir.position != maxListEntries+1 {
		t.Fatalf("read %d entries, want %d", dir.position, maxListEntries+1)
	}
	for _, request := range dir.requests {
		if request > listReadChunk {
			t.Fatalf("requested chunk of %d entries, maximum is %d", request, listReadChunk)
		}
	}
}

func TestReadDirBoundedStopsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir := &fakeDirReader{
		entries:   make([]fs.DirEntry, listReadChunk+1),
		afterRead: cancel,
	}
	if _, err := readDirBounded(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", err)
	}
	if len(dir.requests) != 1 {
		t.Fatalf("ReadDir called %d times after cancellation, want once", len(dir.requests))
	}
}
