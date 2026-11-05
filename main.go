package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"mini-redis/cache"
	"mini-redis/persist"
	"mini-redis/server"
)

const snapshotName = "dump.txt"
const aofName = "appendonly.aof"
const expiryInterval = 100 * time.Millisecond // 10 sweeps/sec, as Redis

func main() {
	dir := flag.String("dir", ".", "directory for persistence files")
	port := flag.Int("port", 8080, "TCP port; 0 picks a free one")
	capacity := flag.Int("capacity", 100, "max keys before LRU eviction")
	appendOnly := flag.Bool("appendonly", true, "log every write to appendonly.aof")
	appendFsync := flag.String("appendfsync", "everysec", "when to fsync the log: always, everysec or no")
	requirePass := flag.String("requirepass", "", "password required from clients (or via MINIREDIS_PASSWORD)")
	flag.Parse()

	pass := *requirePass
	if pass == "" {
		pass = os.Getenv("MINIREDIS_PASSWORD")
	}

	fsync, err := server.ParseFsync(*appendFsync)
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}

	fmt.Println("TS : Starting the Redis-lite")

	// ctx cancelled on Ctrl+C / SIGTERM / SIGHUP: one stop signal for all
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	snapshotFile := filepath.Join(*dir, snapshotName)
	cacheObj := cache.NewSharded(*capacity, cache.DefaultShards)
	srv := server.New(
		cacheObj,
		server.WithSnapshotFile(snapshotFile),
		server.WithFsync(fsync),
		server.WithPort(strconv.Itoa(*port)),
		server.WithRequirePass(pass),
	)

	// half-written temp files from a crash mid-save
	if err := persist.RemoveTemp(*dir, snapshotName); err != nil {
		fmt.Println("Failed to clean temp files:", err)
	}
	if *appendOnly {
		// AOF is the source of truth; dump.txt only read once to migrate
		if err := srv.EnableAOF(filepath.Join(*dir, aofName)); err != nil {
			fmt.Println("Failed to load AOF:", err)
			os.Exit(1)
		}
		fmt.Println("TS : AOF loaded, logging every write, fsync", fsync)
	} else if err := srv.LoadSnapshot(snapshotFile); err != nil {
		fmt.Println("Failed to load snapshot:", err)
	} else {
		fmt.Println("TS : Snapshot loaded (if one existed)")
	}

	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		fmt.Println(err)
		return
	}
	// real address: matters with -port 0
	fmt.Println("TS : Listening on", listener.Addr())
	fmt.Println("TS : Waiting for the client..")

	go cacheObj.RunExpiry(ctx, expiryInterval)
	go srv.RunAOFSync(ctx) // no-op unless everysec
	go srv.Serve(listener)

	<-ctx.Done() // sweeper sees same cancel and exits
	fmt.Println("\nTS : Shutdown signal received, closing clients...")
	// no write may land after this: snapshot then misses nothing
	srv.Shutdown()
	if *appendOnly {
		if err := srv.CloseAOF(); err != nil {
			fmt.Println("AOF close failed:", err)
			os.Exit(1)
		}
		fmt.Println("TS : AOF flushed and closed")
		return
	}
	fmt.Println("TS : Saving snapshot...")
	if err := srv.SaveSnapshot(snapshotFile); err != nil {
		fmt.Println("Snapshot failed:", err)
		os.Exit(1)
	}
	fmt.Println("TS : Snapshot saved to", snapshotFile)
}
