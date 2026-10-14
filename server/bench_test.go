package server_test

import (
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

// whole server over TCP: sharded cache, AOF off or on (everysec),
// pipelined SETs from parallel clients. -mutexprofile shows who waits.
func BenchmarkServerPipelinedSet(b *testing.B) {
	for _, aof := range []bool{false, true} {
		b.Run(fmt.Sprint("aof=", aof), func(b *testing.B) { benchServerSet(b, aof) })
	}
}

func benchServerSet(b *testing.B, aof bool) {
	s := server.New(cache.NewSharded(100_000, cache.DefaultShards))
	if aof {
		if err := s.EnableAOF(filepath.Join(b.TempDir(), "appendonly.aof")); err != nil {
			b.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go s.Serve(ln)

	const pipeline = 16
	var client atomic.Int64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			b.Error(err)
			return
		}
		defer conn.Close()
		r := resp.NewReader(conn)
		id := client.Add(1)
		var batch []byte
		for i := 0; pb.Next(); i++ {
			k := fmt.Sprint("c", id, ":", i%10_000)
			batch = resp.AppendArray(batch, "SET", k, "v")
			if len(batch) > 0 && (i+1)%pipeline == 0 {
				conn.Write(batch)
				batch = batch[:0]
				for range pipeline {
					if _, err := r.ReadReply(); err != nil {
						b.Error(err)
						return
					}
				}
			}
		}
	})
}
