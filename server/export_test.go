package server

import (
	"io"

	"mini-redis/cache"
	"mini-redis/persist"
)

// test-only: snapshot to any writer, e.g. one that blocks
func (s *Server) WriteSnapshotTo(w io.Writer) error {
	return s.writeSnapshot(w)
}

// Entries exposes live state without touching recency.
func (s *Server) Entries() []cache.Entry {
	return s.cache.Entries()
}

// DeleteExpired runs one sweeper round, as the background job would.
func (s *Server) DeleteExpired() {
	s.cache.DeleteExpired(20)
}

// UseAOF wires a log on any file (fakes included), as EnableAOF would.
func (s *Server) UseAOF(a *persist.AOF) {
	s.aof = a
	s.cache.SetLogger(s.logChange)
}

// SetFatal replaces the exit-on-error hook.
func (s *Server) SetFatal(fn func(error)) {
	s.fatal = fn
}

// FlushAOF hands buffered records to the OS, as replies would.
func (s *Server) FlushAOF() error {
	return s.aof.Flush()
}
