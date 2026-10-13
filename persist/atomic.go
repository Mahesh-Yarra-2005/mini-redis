// Package persist puts bytes on disk safely. It knows files and
// fsync, not commands or caches.
package persist

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// WriteFileAtomic replaces dir/name with what write produces.
// All or nothing: a crash leaves the old file or the new, never half.
func WriteFileAtomic(dir, name string, write func(io.Writer) error) (err error) {
	// same dir: rename across filesystems is not atomic
	tmp, err := os.CreateTemp(dir, name+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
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
	// data on disk before the name points at it
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	// rename lives in the dir: sync it, or power loss can undo it
	return SyncDir(dir)
}

// SyncDir makes creates, renames and deletes in dir durable.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	err = d.Sync()
	// some systems reject full sync on a dir: plain fsync instead
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOTTY) {
		err = syscall.Fsync(int(d.Fd()))
	}
	return err
}

// RemoveTemp deletes temp files a crash left behind for name.
func RemoveTemp(dir, name string) error {
	matches, err := filepath.Glob(filepath.Join(dir, name+".*.tmp"))
	if err != nil {
		return err
	}
	for _, m := range matches {
		if err := os.Remove(m); err != nil {
			return err
		}
	}
	return nil
}
