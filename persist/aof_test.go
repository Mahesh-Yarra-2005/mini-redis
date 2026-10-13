package persist_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mini-redis/persist"
)

func TestAOFAppendFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := persist.OpenAOF(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.End(); got != 3 {
		t.Errorf("End of existing file = %d; want 3", got)
	}

	a.Append([]byte("abc"))
	a.Append([]byte("de"))
	if got := a.End(); got != 8 {
		t.Errorf("End after appends = %d; want 8", got)
	}
	// appended but not flushed: not in the file yet
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Errorf("file before Flush = %q; want old", b)
	}
	if err := a.Flush(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "oldabcde" {
		t.Errorf("file after Flush = %q; want oldabcde", b)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// fakeFile writes only half of each write, then fails: disk full
type fakeFile struct {
	bytes.Buffer
	failWrites bool
}

func (f *fakeFile) Write(p []byte) (int, error) {
	if f.failWrites {
		n, _ := f.Buffer.Write(p[:len(p)/2])
		return n, errors.New("no space left on device")
	}
	return f.Buffer.Write(p)
}
func (f *fakeFile) Sync() error  { return nil }
func (f *fakeFile) Close() error { return nil }
func (f *fakeFile) Truncate(size int64) error {
	f.Buffer.Truncate(int(size))
	return nil
}

// partial write must not leave half a record in the log
func TestAOFFailedWriteTruncatesBack(t *testing.T) {
	f := &fakeFile{}
	a := persist.NewAOF(f, 0)
	a.Append([]byte("good"))
	if err := a.Flush(); err != nil {
		t.Fatal(err)
	}

	f.failWrites = true
	a.Append([]byte("half-written"))
	if err := a.Flush(); err == nil {
		t.Fatal("Flush on failing file = nil; want error")
	}
	if got := f.String(); got != "good" {
		t.Errorf("file after failed write = %q; want good (fragment removed)", got)
	}
	// sticky: log no longer trustworthy, every later flush fails
	f.failWrites = false
	a.Append([]byte("more"))
	if err := a.Flush(); err == nil {
		t.Error("Flush after an earlier failure = nil; want sticky error")
	}
}
