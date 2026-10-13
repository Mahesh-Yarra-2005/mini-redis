package server

import (
	"io"

	"mini-redis/cache"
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
