package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strings"
)

func main() {
	fmt.Println("Starting client")

	conn, err := net.Dial("tcp", "localhost:8080")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("TC : Connected to the server")

	reader := bufio.NewReader(os.Stdin)

	for {
		fmt.Print("> ")
		input, err := reader.ReadString('\n')
		if err != nil {
			fmt.Println(err)
			break
		}
		input = strings.TrimSpace(input)
		if input == "" {
			continue
		}

		conn.Write([]byte(input))

		response, err := readCommand(conn)
		if err != nil {
			fmt.Println(err)
			break
		}
		fmt.Println(response)
	}

	conn.Close()
}

func readCommand(conn net.Conn) (string, error) {
	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(buffer[:n])), nil
}
