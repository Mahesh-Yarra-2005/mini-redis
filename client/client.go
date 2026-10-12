package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strings"

	"mini-redis/resp"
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
	replies := resp.NewReader(conn)

	for {
		fmt.Print("> ")
		input, err := reader.ReadString('\n')
		if err != nil {
			fmt.Println(err)
			break
		}
		args := strings.Fields(input)
		if len(args) == 0 {
			continue
		}

		// same wire format redis-cli sends
		conn.Write(resp.AppendArray(nil, args...))

		reply, err := replies.ReadReply()
		if err != nil {
			fmt.Println(err)
			break
		}
		fmt.Println(format(reply))
	}

	conn.Close()
}

// format prints replies the way redis-cli does
func format(r resp.Reply) string {
	switch v := r.(type) {
	case resp.SimpleString:
		return string(v)
	case resp.Error:
		return "(error) " + string(v)
	case resp.Integer:
		return fmt.Sprintf("(integer) %d", v)
	case resp.BulkString:
		return fmt.Sprintf("%q", string(v))
	case resp.NullBulk:
		return "(nil)"
	}
	return fmt.Sprintf("%v", r)
}
