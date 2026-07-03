package main
import (
	"fmt"
	"net"
)
	
func main(){
	fmt.Println("Starting client")
	conn, err := net.Dial("tcp", "localhost:8080")
	if err != nil{
		fmt.Println(err)
		return
	}
	conn.Write([]byte("Hello"))
	fmt.Println("TC : Connected to the server")
	buffer := make([]byte, 1024)

	n, err := conn.Read(buffer)

	fmt.Println(string(buffer[:n]))
	_= conn
}
