package server

import (
	"errors"
	"fmt"
	"net"
	"strings"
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

// readCommand only knows about the socket.
// Its job: Read -> convert to string -> trim -> return.
func readCommand(conn net.Conn) (string, error) {
	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	if err != nil {
		fmt.Println(err)
		return "", err
	}
	cmd := strings.TrimSpace(string(buffer[:n]))
	fmt.Println(cmd)
	return cmd, nil
}

func (s *Server) serveClient(conn net.Conn) {
	defer conn.Close()
	for { // read and reply client until he is sending msgs
		cmd, err := readCommand(conn)
		if err != nil {
			// no read i.e the client is done with requesting
			return
		}
		response := s.Execute(cmd)
		writeResponse(conn, response)
	}
}

// writeResponse only knows about the socket.
// Its job: take a response string -> write it back.
func writeResponse(conn net.Conn, response string) {
	conn.Write([]byte(response + "\n"))
}
