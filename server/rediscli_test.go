package server_test

import (
	"net"
	"os/exec"
	"testing"
)

// real redis-cli = independent judge of our RESP; skip if absent
func TestRedisCLI(t *testing.T) {
	cli, err := exec.LookPath("redis-cli")
	if err != nil {
		t.Skip("redis-cli not installed")
	}
	host, port, err := net.SplitHostPort(serve(t))
	if err != nil {
		t.Fatal(err)
	}

	// piped (non-tty) output: raw values, nil prints as empty line
	steps := []struct {
		args []string
		want string
	}{
		{[]string{"PING"}, "PONG\n"},
		{[]string{"SET", "k", "a b\nc"}, "OK\n"},
		{[]string{"GET", "k"}, "a b\nc\n"},
		{[]string{"DEL", "k", "missing"}, "1\n"},
		{[]string{"GET", "k"}, "\n"},
	}
	for _, st := range steps {
		args := append([]string{"-h", host, "-p", port}, st.args...)
		out, err := exec.Command(cli, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("redis-cli %q: %v\n%s", st.args, err, out)
		}
		if string(out) != st.want {
			t.Errorf("redis-cli %q = %q; want %q", st.args, out, st.want)
		}
	}
}

// TTL commands through real redis-cli, real clock
func TestRedisCLITTL(t *testing.T) {
	cli, err := exec.LookPath("redis-cli")
	if err != nil {
		t.Skip("redis-cli not installed")
	}
	host, port, err := net.SplitHostPort(serve(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []struct {
		args []string
		want string
	}{
		{[]string{"SET", "k", "v", "EX", "100"}, "OK\n"},
		{[]string{"TTL", "k"}, "100\n"},
		{[]string{"PERSIST", "k"}, "1\n"},
		{[]string{"TTL", "k"}, "-1\n"},
	} {
		args := append([]string{"-h", host, "-p", port}, st.args...)
		out, err := exec.Command(cli, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("redis-cli %q: %v\n%s", st.args, err, out)
		}
		if string(out) != st.want {
			t.Errorf("redis-cli %q = %q; want %q", st.args, out, st.want)
		}
	}
}
