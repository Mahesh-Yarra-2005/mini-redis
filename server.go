package main
import (
	"fmt"
	"net"
)

func main() {
	fmt.Println("TS : Starting the Redis-lite")
	listener, err := net.Listen("tcp", ":8080")
	if err != nil{
		fmt.Println(err)
		return
	}
	fmt.Println("TS : Listening on port 8080...")
	fmt.Println("TS : Waiting for the client..")
	conn, err := listener.Accept()
	if err != nil{
		fmt.Print(err)
		return
	}
	fmt.Println("TS : Client connected..")
	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	fmt.Println(string(buffer[:n]))
	conn.Write([]byte("Hi Client"))
	_ = conn;
}