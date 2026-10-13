package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mini-redis/cache"
	"mini-redis/server"
)

const defaultCapacity = 100
const snapshotFile = "dump.txt"
const expiryInterval = 100 * time.Millisecond // 10 sweeps/sec, as Redis

func main() {
	fmt.Println("TS : Starting the Redis-lite")

	// ctx cancelled on Ctrl+C / SIGTERM / SIGHUP: one stop signal for all
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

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

	go cacheObj.RunExpiry(ctx, expiryInterval)
	go srv.Serve(listener)

	<-ctx.Done() // sweeper sees same cancel and exits
	fmt.Println("\nTS : Shutdown signal received, saving snapshot...")
	if err := srv.SaveSnapshot(snapshotFile); err != nil {
		fmt.Println("Snapshot failed:", err)
	} else {
		fmt.Println("TS : Snapshot saved to", snapshotFile)
	}
	os.Exit(0)
}
