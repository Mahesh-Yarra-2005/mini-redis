package server

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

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

type clientConn struct {
	conn          net.Conn
	authenticated bool
	r             *resp.Reader
	w             *bufio.Writer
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

	client := &clientConn{
		conn:          conn,
		authenticated: (s.requirePass == ""),
		r:             resp.NewReader(conn),
		w:             bufio.NewWriter(conn),
	}
	var out []byte

	for { // read and reply client until he is sending msgs
		args, err := client.r.ReadCommand()
		if err != nil {
			// garbage in: tell client, then hang up, like Redis
			if errors.Is(err, resp.ErrProtocol) {
				client.w.Write(resp.Append(nil, resp.Error("ERR "+err.Error())))
				client.w.Flush()
			}
			// no read i.e the client is done with requesting
			return
		}

		cmd := ""
		if len(args) > 0 {
			cmd = strings.ToUpper(args[0])
		}

		var reply resp.Reply
		if !client.authenticated {
			if cmd == "AUTH" {
				reply = s.Execute(args)
				if _, ok := reply.(resp.SimpleString); ok {
					client.authenticated = true
				}
			} else if cmd == "PING" {
				reply = s.Execute(args)
			} else {
				s.metrics.totalCommands.Add(1)
				s.metrics.authFailures.Add(1)
				reply = resp.Error("NOAUTH Authentication required.")
			}
		} else {
			reply = s.Execute(args)
		}

		out = resp.Append(out[:0], reply)
		// reply too big for buffer goes out now: log first
		if len(out) > client.w.Available() {
			s.logBeforeReply()
		}
		client.w.Write(out)
		// pipelined cmds waiting: batch replies, 1 write per batch
		if client.r.Buffered() == 0 {
			s.logBeforeReply() // one log write per batch too
			if err := client.w.Flush(); err != nil {
				return
			}
		}
	}
}
