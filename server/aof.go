package server

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"mini-redis/cache"
	"mini-redis/persist"
	"mini-redis/resp"
)

// Fsync is when the log is forced to disk, as Redis's appendfsync.
type Fsync int

const (
	FsyncEverySec Fsync = iota // default: lose at most ~1s on power loss
	FsyncAlways                // fsync before every reply batch
	FsyncNo                    // OS decides; process crash still safe
)

func (f Fsync) String() string {
	return [...]string{"everysec", "always", "no"}[f]
}

// ParseFsync reads a policy name: always, everysec or no.
func ParseFsync(name string) (Fsync, error) {
	for _, f := range []Fsync{FsyncEverySec, FsyncAlways, FsyncNo} {
		if f.String() == name {
			return f, nil
		}
	}
	return 0, fmt.Errorf("unknown fsync policy %q (want always, everysec or no)", name)
}

// WithFsync sets the log's fsync policy.
func WithFsync(f Fsync) Option {
	return func(s *Server) { s.fsync = f }
}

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
	s.aof, s.aofPath = aof, path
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
// Shards call it in parallel: encode into the log's own buffer under
// the log's lock, never into shared scratch space.
func (s *Server) logChange(ch cache.Change) {
	s.aof.AppendWith(func(b []byte) []byte {
		switch {
		case ch.Deleted:
			return resp.AppendArray(b, "DEL", ch.Key)
		case ch.ExpireAt.IsZero():
			return resp.AppendArray(b, "SET", ch.Key, ch.Value)
		default:
			ms := strconv.FormatInt(ch.ExpireAt.UnixMilli(), 10)
			return resp.AppendArray(b, "SET", ch.Key, ch.Value, "PXAT", ms)
		}
	})
}

// logBeforeReply puts logged records in the OS before any reply
// leaves, so an acknowledged write survives a process crash.
func (s *Server) logBeforeReply() {
	if s.aof == nil {
		return
	}
	var err error
	if s.fsync == FsyncAlways {
		// End, not "my record": covers everything appended so far
		err = s.aof.SyncUpTo(s.aof.End())
	} else {
		err = s.aof.Flush()
	}
	if err != nil {
		s.fatal(err)
	}
}

// RunAOFSync fsyncs once a second under everysec, until ctx ends.
func (s *Server) RunAOFSync(ctx context.Context) {
	if s.aof == nil || s.fsync != FsyncEverySec {
		return
	}
	s.aof.RunSyncEvery(ctx, time.Second, s.fatal)
}

// rewriteAOF compacts the log to one record per live key.
// Stop-the-world: all clients wait; fine for small caches. Redis 7
// avoids the pause with a multi-part AOF (Phase 6 stretch).
func (s *Server) rewriteAOF(args []string) resp.Reply {
	if len(args) != 1 {
		return wrongArgs(args[0])
	}
	if s.aof == nil {
		return resp.Error("ERR append only file is disabled")
	}
	err := s.cache.Exclusive(func(entries []cache.Entry) error {
		return s.aof.Rewrite(s.aofPath, func(w io.Writer) error {
			return writeEntries(w, entries)
		})
	})
	if err != nil {
		return resp.Error("ERR " + err.Error())
	}
	return resp.SimpleString("OK")
}

// CloseAOF flushes, fsyncs and closes the log. Call after Shutdown.
func (s *Server) CloseAOF() error {
	if s.aof == nil {
		return nil
	}
	return s.aof.Close()
}
