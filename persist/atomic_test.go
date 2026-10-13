package persist_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mini-redis/persist"
)

func writeString(s string) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := io.WriteString(w, s)
		return err
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// only the target may remain; no temp files
func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != name {
			t.Errorf("leftover file %q in dir", e.Name())
		}
	}
}

func TestWriteFileAtomicCreatesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dump.txt")

	if err := persist.WriteFileAtomic(dir, "dump.txt", writeString("v1")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "v1" {
		t.Errorf("content = %q; want v1", got)
	}
	if err := persist.WriteFileAtomic(dir, "dump.txt", writeString("v2")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "v2" {
		t.Errorf("content = %q; want v2", got)
	}
	assertOnlyFile(t, dir, "dump.txt")
}

// crash stand-in: write fails halfway; old file must survive whole
func TestWriteFileAtomicWriteFailureKeepsOld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dump.txt")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("disk on fire")
	err := persist.WriteFileAtomic(dir, "dump.txt", func(w io.Writer) error {
		io.WriteString(w, "half of the new")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v; want %v", err, boom)
	}
	if got := readFile(t, path); got != "old" {
		t.Errorf("content = %q; want old (untouched)", got)
	}
	assertOnlyFile(t, dir, "dump.txt")
}

func TestWriteFileAtomicRenameFailureKeepsOld(t *testing.T) {
	dir := t.TempDir()
	// target is a non-empty directory: rename over it fails
	target := filepath.Join(dir, "dump.txt")
	if err := os.MkdirAll(filepath.Join(target, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := persist.WriteFileAtomic(dir, "dump.txt", writeString("new")); err == nil {
		t.Fatal("WriteFileAtomic over a non-empty dir = nil; want error")
	}
	if fi, err := os.Stat(filepath.Join(target, "inner")); err != nil || !fi.IsDir() {
		t.Errorf("target changed: %v", err)
	}
	assertOnlyFile(t, dir, "dump.txt")
}

func TestSyncDir(t *testing.T) {
	if err := persist.SyncDir(t.TempDir()); err != nil {
		t.Fatalf("SyncDir: %v", err)
	}
	if err := persist.SyncDir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("SyncDir of missing dir = nil; want error")
	}
}

// temp files from a crash mid-save are removed; others untouched
func TestRemoveTemp(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"dump.txt", "dump.txt.123.tmp", "dump.txt.456.tmp", "other.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := persist.RemoveTemp(dir, "dump.txt"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if len(got) != 2 || got[0] != "dump.txt" || got[1] != "other.tmp" {
		t.Errorf("files after RemoveTemp = %q; want [dump.txt other.tmp]", got)
	}
}
