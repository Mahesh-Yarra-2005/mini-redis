package persist

import (
	"fmt"
	"os"
	"sync"
)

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
	mu      sync.Mutex
	f       File
	buf     []byte // appended, not yet written
	written int64  // file size after last good write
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
	return &AOF{f: f, written: size}
}

// Append adds one encoded record to the in-memory buffer.
func (a *AOF) Append(p []byte) {
	a.mu.Lock()
	a.buf = append(a.buf, p...)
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

// Close flushes, fsyncs and closes the log.
func (a *AOF) Close() error {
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
