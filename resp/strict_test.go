package resp_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"mini-redis/resp"
)

// strict: log files hold only RESP arrays; inline text is corruption
func TestStrictReaderRejectsInline(t *testing.T) {
	for _, input := range []string{"SET a 1\n", "\r\n", "   \n"} {
		_, err := resp.NewStrictReader(strings.NewReader(input)).ReadCommand()
		if !errors.Is(err, resp.ErrProtocol) {
			t.Errorf("strict ReadCommand(%q) error = %v; want ErrProtocol", input, err)
		}
	}
	args, err := resp.NewStrictReader(strings.NewReader("*1\r\n$4\r\nPING\r\n")).ReadCommand()
	if err != nil || len(args) != 1 || args[0] != "PING" {
		t.Errorf("strict array = %q, %v; want [PING]", args, err)
	}
}

// Offset = bytes consumed by complete commands, despite read-ahead buffering
func TestReaderOffset(t *testing.T) {
	first := string(resp.AppendArray(nil, "SET", "a", "1"))
	second := string(resp.AppendArray(nil, "DEL", "a"))
	r := resp.NewStrictReader(strings.NewReader(first + second + "*2\r\n$3"))

	if got := r.Offset(); got != 0 {
		t.Errorf("Offset before reading = %d; want 0", got)
	}
	r.ReadCommand()
	if got, want := r.Offset(), int64(len(first)); got != want {
		t.Errorf("Offset after 1st = %d; want %d", got, want)
	}
	r.ReadCommand()
	if got, want := r.Offset(), int64(len(first+second)); got != want {
		t.Errorf("Offset after 2nd = %d; want %d", got, want)
	}
	if _, err := r.ReadCommand(); err != io.ErrUnexpectedEOF {
		t.Errorf("torn tail error = %v; want io.ErrUnexpectedEOF", err)
	}
}
