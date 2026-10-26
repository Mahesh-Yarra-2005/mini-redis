package server

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"

	"mini-redis/resp"
)

// Serve accepts clients until ln closes, one goroutine each.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		ln.Close()
		return net.ErrClosed
	}
	s.listeners[ln] = struct{}{}
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && (s.port == "" || s.port == "0") {
		s.port = strconv.Itoa(addr.Port)
	}
	s.mu.Unlock()

	for {
		conn, err := ln.Accept()
		if err != nil {
			// closed listener: stop, else loop spins forever
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			fmt.Println(err)
			continue
		}
		if !s.track(conn) {
			conn.Close() // accepted as Shutdown began
			continue
		}
		s.metrics.totalConnections.Add(1)
		s.metrics.activeClients.Add(1)
		fmt.Println("TS : Client connected..")
		go s.serveClient(conn)
	}
}

// track registers conn for Shutdown; false if already shutting down.
func (s *Server) track(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = struct{}{}
	s.clients.Add(1)
	return true
}

// Shutdown stops accepting, closes every client, and waits for
// in-flight commands to finish. After it returns no write can land.
func (s *Server) Shutdown() {
	s.mu.Lock()
	s.closing = true
	for ln := range s.listeners {
		ln.Close()
	}
	// blocked Reads fail -> goroutines exit after current command
	for conn := range s.conns {
		conn.Close()
	}
	s.mu.Unlock()
	s.clients.Wait()
}

func (s *Server) serveClient(conn net.Conn) {
	defer func() {
		conn.Close()
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		s.clients.Done()
		s.metrics.activeClients.Add(-1)
	}()
	r := resp.NewReader(conn)
	w := bufio.NewWriter(conn)
	var out []byte

	for { // read and reply client until he is sending msgs
		args, err := r.ReadCommand()
		if err != nil {
			// garbage in: tell client, then hang up, like Redis
			if errors.Is(err, resp.ErrProtocol) {
				w.Write(resp.Append(nil, resp.Error("ERR "+err.Error())))
				w.Flush()
			}
			// no read i.e the client is done with requesting
			return
		}
		out = resp.Append(out[:0], s.Execute(args))
		// reply too big for buffer goes out now: log first
		if len(out) > w.Available() {
			s.logBeforeReply()
		}
		w.Write(out)
		// pipelined cmds waiting: batch replies, 1 write per batch
		if r.Buffered() == 0 {
			s.logBeforeReply() // one log write per batch too
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}
