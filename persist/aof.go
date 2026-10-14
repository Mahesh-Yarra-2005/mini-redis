package persist

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// rewriteHook lets tests fail a rewrite at a step; nil in production.
var rewriteHook func(step string) error

func hook(step string) error {
	if rewriteHook == nil {
		return nil
	}
	return rewriteHook(step)
}

// File is what the AOF needs from a file; tests fake it.
type File interface {
	Write(p []byte) (int, error)
	Sync() error
	Truncate(size int64) error
	Close() error
}

// AOF is an append-only log. Append buffers in memory (cheap, safe
// under the cache lock); Flush hands bytes to the OS.
type AOF struct {
	syncMu  sync.Mutex // one fsync at a time; taken before mu
	mu      sync.Mutex
	f       File
	buf     []byte // appended, not yet written
	written int64  // file size after last good write
	synced  int64  // bytes known durable
	err     error  // sticky: once broken, log is untrustworthy
}

// OpenAOF opens path for appending, creating it if missing.
func OpenAOF(path string) (*AOF, error) {
	// O_APPEND: every write lands at the end, even after Truncate
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return NewAOF(f, fi.Size()), nil
}

// NewAOF wraps an already open file of the given size.
func NewAOF(f File, size int64) *AOF {
	return &AOF{f: f, written: size, synced: size}
}

// Append adds one encoded record to the in-memory buffer.
func (a *AOF) Append(p []byte) {
	a.mu.Lock()
	a.buf = append(a.buf, p...)
	a.mu.Unlock()
}

// AppendWith lets fn encode a record straight into the buffer, under
// the log's lock: safe for concurrent callers, no copy, no scratch.
func (a *AOF) AppendWith(fn func([]byte) []byte) {
	a.mu.Lock()
	a.buf = fn(a.buf)
	a.mu.Unlock()
}

// End is the log size counting unflushed bytes.
func (a *AOF) End() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.written + int64(len(a.buf))
}

// Flush writes buffered records to the OS (not yet fsynced).
func (a *AOF) Flush() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.flushLocked()
}

func (a *AOF) flushLocked() error {
	if a.err != nil {
		return a.err
	}
	if len(a.buf) == 0 {
		return nil
	}
	n, err := a.f.Write(a.buf)
	if err != nil {
		// half a record mid-file = corrupt log on restart: cut it off
		if n > 0 {
			a.f.Truncate(a.written)
		}
		a.err = fmt.Errorf("aof write: %w", err)
		return a.err
	}
	a.written += int64(n)
	a.buf = a.buf[:0]
	return nil
}

// SyncUpTo makes the first off bytes durable. Group commit: one
// fsync covers every writer queued behind it.
func (a *AOF) SyncUpTo(off int64) error {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()

	a.mu.Lock()
	if a.err != nil {
		defer a.mu.Unlock()
		return a.err
	}
	if a.synced >= off {
		a.mu.Unlock()
		return nil // an earlier fsync already covered it
	}
	if err := a.flushLocked(); err != nil {
		a.mu.Unlock()
		return err
	}
	target := a.written
	a.mu.Unlock()

	// slow part outside mu: appends keep flowing meanwhile
	err := a.f.Sync()

	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		// never retry: failed fsync may already have dropped the data
		a.err = fmt.Errorf("aof sync: %w", err)
		return a.err
	}
	a.synced = max(a.synced, target)
	return nil
}

// RunSyncEvery fsyncs written bytes every interval until ctx ends.
// The everysec policy: power loss costs at most about one interval.
func (a *AOF) RunSyncEvery(ctx context.Context, interval time.Duration, onErr func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.mu.Lock()
			written := a.written // only what already reached the OS
			a.mu.Unlock()
			if err := a.SyncUpTo(written); err != nil {
				onErr(err)
				return
			}
		}
	}
}

// Rewrite replaces the log at path with what write produces and
// switches appends to it. Caller blocks all changes meanwhile.
// Failure before the rename: old log untouched and still live.
func (a *AOF) Rewrite(path string, write func(io.Writer) error) (err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if err != nil && !renamed {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	w := bufio.NewWriter(tmp)
	if err = write(w); err != nil {
		return err
	}
	if err = w.Flush(); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = hook("synced"); err != nil {
		return err
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	// reopen for appending before rename: fd follows the file, not
	// the name, so after rename it already points at the live log
	next, err := os.OpenFile(tmp.Name(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	tmp.Close()
	if err = hook("rename"); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		next.Close()
		return err
	}
	renamed = true

	a.syncMu.Lock()
	a.mu.Lock()
	// pending records: changes already in new file, replies not yet
	// sent (they wait for a flush). Safe to drop from the old file.
	old := a.f
	a.f, a.buf, a.written, a.synced = next, a.buf[:0], size, size
	a.mu.Unlock()
	a.syncMu.Unlock()
	old.Close()

	// rename not durable until dir synced; live log already switched,
	// so a failure here leaves the log broken: next write stops server
	if err = SyncDir(dir); err != nil {
		a.mu.Lock()
		a.err = fmt.Errorf("aof rewrite: %w", err)
		a.mu.Unlock()
		return a.err
	}
	return nil
}

// Close flushes, fsyncs and closes the log.
func (a *AOF) Close() error {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.flushLocked(); err != nil {
		a.f.Close()
		return err
	}
	if err := a.f.Sync(); err != nil {
		a.f.Close()
		return fmt.Errorf("aof sync: %w", err)
	}
	return a.f.Close()
}
