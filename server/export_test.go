package server

import "io"

// test-only: snapshot to any writer, e.g. one that blocks
func (s *Server) WriteSnapshotTo(w io.Writer) error {
	return s.writeSnapshot(w)
}
