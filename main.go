package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"mini-redis/cache"
	"mini-redis/server"
)

const defaultCapacity = 100
const snapshotFile = "dump.txt"

func main() {
	fmt.Println("TS : Starting the Redis-lite")

	cacheObj := cache.NewLRUCache(defaultCapacity)
	srv := server.New(cacheObj)

	if err := srv.LoadSnapshot(snapshotFile); err != nil {
		fmt.Println("Failed to load snapshot:", err)
	} else {
		fmt.Println("TS : Snapshot loaded (if one existed)")
	}

	listener, err := net.Listen("tcp", ":8080")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("TS : Listening on port 8080...")
	fmt.Println("TS : Waiting for the client..")

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go srv.Serve(listener)

	<-sigChan
	fmt.Println("\nTS : Shutdown signal received, saving snapshot...")
	if err := cacheObj.Snapshot(snapshotFile); err != nil {
		fmt.Println("Snapshot failed:", err)
	} else {
		fmt.Println("TS : Snapshot saved to", snapshotFile)
	}
	os.Exit(0)
}
