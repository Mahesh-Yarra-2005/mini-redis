package server_test

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
	"mini-redis/persist"
	"mini-redis/resp"
	"mini-redis/server"
)

// diskFake tracks bytes handed to the OS and bytes made durable
type diskFake struct {
	mu      sync.Mutex
	written int64
	synced  int64
	syncErr error
}

func (d *diskFake) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.written += int64(len(p))
	return len(p), nil
}

func (d *diskFake) Sync() error {
	d.mu.Lock()
	covered := d.written
	d.mu.Unlock()
	time.Sleep(200 * time.Microsecond) // slow disk widens race windows
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.syncErr != nil {
		return d.syncErr
	}
	d.synced = max(d.synced, covered)
	return nil
}

func (d *diskFake) Truncate(int64) error { return nil }
func (d *diskFake) Close() error         { return nil }

func (d *diskFake) state() (written, synced int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.written, d.synced
}

func serveWith(t *testing.T, s *server.Server) net.Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go s.Serve(ln)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// No reply may reach the client before its record is written (no,
// everysec) or fsynced (always) - even when a pipelined batch
// overflows the 4 KB reply buffer and replies leave mid-batch.
func TestRepliesWaitForLog(t *testing.T) {
	for _, policy := range []server.Fsync{server.FsyncAlways, server.FsyncEverySec, server.FsyncNo} {
		t.Run(policy.String(), func(t *testing.T) {
			disk := &diskFake{}
			s := server.New(cache.NewLRUCache(2000), server.WithFsync(policy))
			s.UseAOF(persist.NewAOF(disk, 0))
			conn := serveWith(t, s)

			const n = 1000 // 1000 x "+OK\r\n" = 5000 bytes > 4 KB buffer
			var batch []byte
			var ends []int64 // log size once record i is in
			var logSize int64
			for i := 0; i < n; i++ {
				k := fmt.Sprint(i)
				batch = resp.AppendArray(batch, "SET", k, k)
				logSize += int64(len(resp.AppendArray(nil, "SET", k, k)))
				ends = append(ends, logSize)
			}
			if _, err := conn.Write(batch); err != nil {
				t.Fatal(err)
			}

			r := resp.NewReader(conn)
			for i := 0; i < n; i++ {
				if _, err := r.ReadReply(); err != nil {
					t.Fatal(err)
				}
				written, synced := disk.state()
				durable := written
				if policy == server.FsyncAlways {
					durable = synced
				}
				if durable < ends[i] {
					t.Fatalf("reply %d arrived with %d log bytes durable; needs %d", i, durable, ends[i])
				}
			}
		})
	}
}

// fsync failed: memory and disk may disagree, the server must stop
func TestFsyncErrorIsFatal(t *testing.T) {
	disk := &diskFake{syncErr: errors.New("I/O error")}
	s := server.New(cache.NewLRUCache(10), server.WithFsync(server.FsyncAlways))
	s.UseAOF(persist.NewAOF(disk, 0))
	fatal := make(chan error, 1)
	s.SetFatal(func(err error) {
		select {
		case fatal <- err:
		default:
		}
	})
	conn := serveWith(t, s)
	conn.Write(resp.AppendArray(nil, "SET", "k", "v"))

	select {
	case err := <-fatal:
		if !errors.Is(err, disk.syncErr) {
			t.Errorf("fatal error = %v; want wrapping %v", err, disk.syncErr)
		}
	case <-time.After(time.Second):
		t.Fatal("fsync error did not reach the fatal hook")
	}
}

func TestParseFsync(t *testing.T) {
	for in, want := range map[string]server.Fsync{
		"always": server.FsyncAlways, "everysec": server.FsyncEverySec, "no": server.FsyncNo,
	} {
		if got, err := server.ParseFsync(in); err != nil || got != want {
			t.Errorf("ParseFsync(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := server.ParseFsync("sometimes"); err == nil {
		t.Error("ParseFsync(sometimes) = nil error; want error")
	}
}
