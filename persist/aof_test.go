package persist_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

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

// countingFile tracks bytes written and bytes covered by Sync
type countingFile struct {
	mu        sync.Mutex
	written   int64
	synced    int64
	syncs     int
	syncDelay time.Duration
	syncErr   error
}

func (f *countingFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written += int64(len(p))
	return len(p), nil
}

func (f *countingFile) Sync() error {
	f.mu.Lock()
	covered := f.written // fsync covers what was written before it began
	f.mu.Unlock()
	time.Sleep(f.syncDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.syncErr != nil {
		return f.syncErr
	}
	f.synced = max(f.synced, covered)
	f.syncs++
	return nil
}

func (f *countingFile) Truncate(int64) error { return nil }
func (f *countingFile) Close() error         { return nil }

func (f *countingFile) state() (written, synced int64, syncs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written, f.synced, f.syncs
}

func TestSyncUpToMakesBytesDurable(t *testing.T) {
	f := &countingFile{}
	a := persist.NewAOF(f, 0)
	a.Append([]byte("0123456789"))
	if err := a.SyncUpTo(a.End()); err != nil {
		t.Fatal(err)
	}
	if w, s, _ := f.state(); w != 10 || s != 10 {
		t.Errorf("written %d, synced %d; want 10, 10", w, s)
	}
	// already covered: no second fsync
	if err := a.SyncUpTo(10); err != nil {
		t.Fatal(err)
	}
	if _, _, n := f.state(); n != 1 {
		t.Errorf("syncs = %d; want 1 (offset already durable)", n)
	}
}

// group commit: 50 writers waiting on a slow disk share fsyncs
func TestSyncUpToGroupCommit(t *testing.T) {
	f := &countingFile{syncDelay: 20 * time.Millisecond}
	a := persist.NewAOF(f, 0)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.Append([]byte("record"))
			if err := a.SyncUpTo(a.End()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	w, s, n := f.state()
	if s != w || w != 300 {
		t.Errorf("written %d, synced %d; want 300, 300", w, s)
	}
	if n >= 50 {
		t.Errorf("%d fsyncs for 50 writers; want far fewer (group commit)", n)
	}
	t.Logf("50 writers, %d fsyncs", n)
}

func TestSyncErrorIsSticky(t *testing.T) {
	f := &countingFile{syncErr: errors.New("I/O error")}
	a := persist.NewAOF(f, 0)
	a.Append([]byte("x"))
	if err := a.SyncUpTo(a.End()); err == nil {
		t.Fatal("SyncUpTo with failing fsync = nil; want error")
	}
	// never retried: a failed fsync may have dropped the data
	f.syncErr = nil
	a.Append([]byte("y"))
	if err := a.Flush(); err == nil {
		t.Error("Flush after failed fsync = nil; want sticky error")
	}
}

func TestRunSyncEvery(t *testing.T) {
	f := &countingFile{}
	a := persist.NewAOF(f, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.RunSyncEvery(ctx, 5*time.Millisecond, func(err error) { t.Error(err) })
		close(done)
	}()

	a.Append([]byte("abc"))
	a.Flush()
	deadline := time.Now().Add(time.Second)
	for _, s, _ := f.state(); s != 3 && time.Now().Before(deadline); _, s, _ = f.state() {
		time.Sleep(time.Millisecond)
	}
	if _, s, _ := f.state(); s != 3 {
		t.Errorf("synced %d after waiting; want 3", s)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunSyncEvery did not return after cancel")
	}
}

// AppendWith encodes straight into the log buffer under its lock:
// concurrent callers need no shared scratch space
func TestAppendWithConcurrent(t *testing.T) {
	f := &countingFile{}
	a := persist.NewAOF(f, 0)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				a.AppendWith(func(b []byte) []byte { return append(b, "0123456789"...) })
			}
		}()
	}
	wg.Wait()
	if got := a.End(); got != 20*100*10 {
		t.Errorf("End = %d; want %d", got, 20*100*10)
	}
}
