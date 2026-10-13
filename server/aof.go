package server

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"mini-redis/cache"
	"mini-redis/persist"
	"mini-redis/resp"
)

// EnableAOF loads state from the log at path, then logs every change.
// No log yet: legacy snapshot (if any) becomes its first content.
func (s *Server) EnableAOF(path string) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	if err := persist.RemoveTemp(dir, name); err != nil {
		return err
	}

	_, err := os.Stat(path)
	switch {
	case err == nil:
		if err := s.replayAOF(path); err != nil {
			return err
		}
	case os.IsNotExist(err):
		if s.snapshotFile != "" {
			if err := s.LoadSnapshot(s.snapshotFile); err != nil {
				return err
			}
		}
		// atomic: crash here leaves no log, migration reruns next start
		if err := persist.WriteFileAtomic(dir, name, s.writeSnapshot); err != nil {
			return err
		}
	default:
		return err
	}

	aof, err := persist.OpenAOF(path)
	if err != nil {
		return err
	}
	s.aof = aof
	// installed only now: replay above never re-logged itself
	s.cache.SetLogger(s.logChange)
	return nil
}

// replayAOF applies every complete record. A partial last record is a
// crash mid-append: cut it off. Garbage before the end: refuse.
func (s *Server) replayAOF(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	r := resp.NewStrictReader(f)
	for {
		good := r.Offset()
		args, err := r.ReadCommand()
		switch {
		case err == io.EOF:
			return nil
		case err == io.ErrUnexpectedEOF:
			fmt.Printf("TS : AOF ends with a partial record at byte %d, truncating\n", good)
			if err := f.Truncate(good); err != nil {
				return err
			}
			// durable before new appends land after it
			return f.Sync()
		case err != nil:
			return fmt.Errorf("aof corrupt at byte %d: %w", good, err)
		}
		if e, ok := s.Execute(args).(resp.Error); ok {
			return fmt.Errorf("aof replay at byte %d (%s): %s", good, args[0], e)
		}
	}
}

// logChange encodes one change as a whole-state record.
// Runs under the cache lock: scratch needs no lock of its own.
func (s *Server) logChange(ch cache.Change) {
	switch {
	case ch.Deleted:
		s.scratch = resp.AppendArray(s.scratch[:0], "DEL", ch.Key)
	case ch.ExpireAt.IsZero():
		s.scratch = resp.AppendArray(s.scratch[:0], "SET", ch.Key, ch.Value)
	default:
		ms := strconv.FormatInt(ch.ExpireAt.UnixMilli(), 10)
		s.scratch = resp.AppendArray(s.scratch[:0], "SET", ch.Key, ch.Value, "PXAT", ms)
	}
	s.aof.Append(s.scratch)
}

// logBeforeReply puts logged records in the OS before any reply
// leaves, so an acknowledged write survives a process crash.
func (s *Server) logBeforeReply() {
	if s.aof == nil {
		return
	}
	if err := s.aof.Flush(); err != nil {
		s.fatal(err)
	}
}

// CloseAOF flushes, fsyncs and closes the log. Call after Shutdown.
func (s *Server) CloseAOF() error {
	if s.aof == nil {
		return nil
	}
	return s.aof.Close()
}
