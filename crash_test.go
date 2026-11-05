package main

import (
	"bufio"
	"fmt"
	"math/rand/v2"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"mini-redis/resp"
)

const (
	crashRounds  = 20
	crashClients = 4
	crashBatch   = 50 // SETs per pipelined write
)

// buildServer compiles this module's binary into a temp dir.
func buildServer(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mini-redis")
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

type proc struct {
	cmd  *exec.Cmd
	addr string
	out  *strings.Builder // everything the server printed
	mu   *sync.Mutex
}

func (p *proc) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.String()
}

// startServer runs the binary and waits for its "Listening on" line.
func startServer(t *testing.T, bin, dir, policy string) *proc {
	t.Helper()
	cmd := exec.Command(bin, "-dir", dir, "-port", "0", "-capacity", "1000000", "-appendfsync", policy, "-requirepass", "")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{cmd: cmd, out: &strings.Builder{}, mu: &sync.Mutex{}}
	ready := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			p.mu.Lock()
			p.out.WriteString(line + "\n")
			p.mu.Unlock()
			if strings.HasPrefix(line, "TS : Listening on ") {
				_, port, _ := net.SplitHostPort(strings.TrimPrefix(line, "TS : Listening on "))
				ready <- "127.0.0.1:" + port
			}
		}
	}()
	select {
	case p.addr = <-ready:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("server not ready:\n%s", p.output())
	}
	return p
}

func key(round, client, i int) string { return fmt.Sprintf("r%d:c%d:%d", round, client, i) }

// writer pipelines SETs until the connection dies; returns how many
// it sent and how many got +OK (always a prefix: one connection).
func writer(addr string, round, client int) (sent, acked int) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return 0, 0
	}
	defer conn.Close()
	r := resp.NewReader(conn)
	for {
		var batch []byte
		for i := sent; i < sent+crashBatch; i++ {
			k := key(round, client, i)
			batch = resp.AppendArray(batch, "SET", k, k)
		}
		if _, err := conn.Write(batch); err != nil {
			return sent, acked
		}
		sent += crashBatch
		for j := 0; j < crashBatch; j++ {
			reply, err := r.ReadReply()
			if err != nil {
				return sent, acked
			}
			if reply != resp.SimpleString("OK") {
				return sent, acked
			}
			acked++
		}
	}
}

// verify checks one round's keys: acked all present, present set is
// a prefix 0..m-1 of what was sent, values intact.
func verify(t *testing.T, addr string, round int, sent, acked []int) (total int) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := resp.NewReader(conn)
	for c := 0; c < crashClients; c++ {
		var batch []byte
		for i := 0; i < sent[c]; i++ {
			batch = resp.AppendArray(batch, "GET", key(round, c, i))
		}
		conn.Write(batch)
		present := 0
		gap := false
		for i := 0; i < sent[c]; i++ {
			reply, err := r.ReadReply()
			if err != nil {
				t.Fatalf("verify GET: %v", err)
			}
			switch v := reply.(type) {
			case resp.BulkString:
				if string(v) != key(round, c, i) {
					t.Errorf("round %d client %d key %d = %q; corrupted", round, c, i, v)
				}
				if gap {
					t.Errorf("round %d client %d: key %d present after a missing key (log order broken)", round, c, i)
				}
				present++
			case resp.NullBulk:
				gap = true
			default:
				t.Fatalf("unexpected reply %#v", reply)
			}
		}
		if present < acked[c] {
			t.Errorf("round %d client %d: %d keys present, but %d were acknowledged", round, c, present, acked[c])
		}
		total += present
	}
	return total
}

// SIGKILL mid-write (and maybe mid-rewrite), restart, check, 20 times
// per policy. Proves
// write-before-reply. Not fsync: SIGKILL keeps the OS page cache.
func TestCrashRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("crash test builds and kills real processes; skipped with -short")
	}
	bin := buildServer(t)

	for _, policy := range []string{"always", "everysec", "no"} {
		t.Run(policy, func(t *testing.T) {
			dir := t.TempDir()
			rng := rand.New(rand.NewPCG(42, uint64(len(policy))))
			totalAcked, totalPresent, midRewrite := 0, 0, 0

			for round := 0; round < crashRounds; round++ {
				p := startServer(t, bin, dir, policy)

				sent := make([]int, crashClients)
				acked := make([]int, crashClients)
				var wg sync.WaitGroup
				for c := 0; c < crashClients; c++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						sent[c], acked[c] = writer(p.addr, round, c)
					}()
				}
				killAfter := time.Duration(20+rng.IntN(180)) * time.Millisecond
				// three compactions per round at random moments: some
				// kills land mid-rewrite
				for range 3 {
					rewriteAfter := time.Duration(rng.Int64N(int64(killAfter)))
					wg.Add(1)
					go func() {
						defer wg.Done()
						time.Sleep(rewriteAfter)
						if conn, err := net.Dial("tcp", p.addr); err == nil {
							conn.Write(resp.AppendArray(nil, "BGREWRITEAOF"))
							resp.NewReader(conn).ReadReply()
							conn.Close()
						}
					}()
				}
				time.Sleep(killAfter)
				p.cmd.Process.Kill() // SIGKILL: no shutdown code runs
				p.cmd.Wait()
				wg.Wait()
				// temp file left = killed mid-rewrite, before the rename
				if tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(tmps) > 0 {
					midRewrite++
				}

				q := startServer(t, bin, dir, policy)
				present := verify(t, q.addr, round, sent, acked)
				for c := range acked {
					totalAcked += acked[c]
				}
				totalPresent += present
				q.cmd.Process.Kill()
				q.cmd.Wait()
				if strings.Contains(q.output(), "FATAL") || strings.Contains(q.output(), "Failed") {
					t.Fatalf("round %d restart reported an error:\n%s", round, q.output())
				}
				if t.Failed() {
					t.Fatalf("round %d failed; server output:\n%s", round, q.output())
				}
			}
			t.Logf("%d rounds: %d writes acknowledged, %d present after crashes; %d kills mid-rewrite", crashRounds, totalAcked, totalPresent, midRewrite)
		})
	}
}
