package resp_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"mini-redis/resp"
)

func TestAppendReply(t *testing.T) {
	tests := []struct {
		reply resp.Reply
		want  string
	}{
		{resp.SimpleString("OK"), "+OK\r\n"},
		{resp.Error("ERR bad"), "-ERR bad\r\n"},
		{resp.Integer(42), ":42\r\n"},
		{resp.Integer(-1), ":-1\r\n"},
		{resp.BulkString("hello world"), "$11\r\nhello world\r\n"},
		{resp.BulkString(""), "$0\r\n\r\n"},
		{resp.BulkString("a\r\nb"), "$4\r\na\r\nb\r\n"},
		{resp.NullBulk{}, "$-1\r\n"},
		// CR/LF would end the line early: replaced
		{resp.Error("ERR x\r\ny"), "-ERR x  y\r\n"},
		{resp.SimpleString("a\nb"), "+a b\r\n"},
	}
	for _, tt := range tests {
		if got := string(resp.Append(nil, tt.reply)); got != tt.want {
			t.Errorf("Append(%#v) = %q; want %q", tt.reply, got, tt.want)
		}
	}
}

func TestAppendArray(t *testing.T) {
	got := string(resp.AppendArray(nil, "SET", "k", "a b"))
	want := "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$3\r\na b\r\n"
	if got != want {
		t.Errorf("AppendArray = %q; want %q", got, want)
	}
}

// every reply type survives Append -> ReadReply
func TestReadReplyRoundTrip(t *testing.T) {
	replies := []resp.Reply{
		resp.SimpleString("PONG"),
		resp.Error("ERR unknown command"),
		resp.Integer(7),
		resp.BulkString("a\r\nb c"),
		resp.BulkString(""),
		resp.NullBulk{},
	}
	var wire []byte
	for _, r := range replies {
		wire = resp.Append(wire, r)
	}

	rd := resp.NewReader(strings.NewReader(string(wire)))
	for _, want := range replies {
		got, err := rd.ReadReply()
		if err != nil {
			t.Fatalf("ReadReply: %v", err)
		}
		if got != want {
			t.Errorf("ReadReply = %#v; want %#v", got, want)
		}
	}
	if _, err := rd.ReadReply(); err != io.EOF {
		t.Errorf("final error = %v; want io.EOF", err)
	}
}

func TestReadReplyErrors(t *testing.T) {
	for _, input := range []string{"?x\r\n", ":abc\r\n", "$-2\r\n", "+OK\n"} {
		_, err := resp.NewReader(strings.NewReader(input)).ReadReply()
		if !errors.Is(err, resp.ErrProtocol) {
			t.Errorf("ReadReply(%q) error = %v; want ErrProtocol", input, err)
		}
	}
}
