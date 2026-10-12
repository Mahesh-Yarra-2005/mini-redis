package server

import (
	"bufio"
	"errors"
	"fmt"
	"net"

	"mini-redis/resp"
)

// Serve accepts clients until ln closes, one goroutine each.
func (s *Server) Serve(ln net.Listener) error {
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
		fmt.Println("TS : Client connected..")
		go s.serveClient(conn)
	}
}

func (s *Server) serveClient(conn net.Conn) {
	defer conn.Close()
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
		w.Write(out)
		// pipelined cmds waiting: batch replies, 1 write per batch
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}
