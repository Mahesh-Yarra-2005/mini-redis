package resp_test

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"mini-redis/resp"
)

// readAll reads commands until first error
func readAll(r io.Reader) ([][]string, error) {
	rd := resp.NewReader(r)
	var cmds [][]string
	for {
		args, err := rd.ReadCommand()
		if err != nil {
			return cmds, err
		}
		cmds = append(cmds, args)
	}
}

func TestReadCommand(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  [][]string
	}{
		{"array", "*1\r\n$4\r\nPING\r\n", [][]string{{"PING"}}},
		{"value with space", "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$11\r\nhello world\r\n", [][]string{{"SET", "k", "hello world"}}},
		{"value with CRLF", "*2\r\n$3\r\nGET\r\n$4\r\na\r\nb\r\n", [][]string{{"GET", "a\r\nb"}}},
		{"empty value", "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$0\r\n\r\n", [][]string{{"SET", "k", ""}}},
		{"binary value", "*2\r\n$3\r\nGET\r\n$2\r\n\x00\xff\r\n", [][]string{{"GET", "\x00\xff"}}},
		{"pipelined", "*1\r\n$4\r\nPING\r\n*2\r\n$3\r\nGET\r\n$1\r\na\r\n", [][]string{{"PING"}, {"GET", "a"}}},
		{"empty array skipped", "*0\r\n*1\r\n$4\r\nPING\r\n", [][]string{{"PING"}}},
		{"inline CRLF", "PING\r\n", [][]string{{"PING"}}},
		{"inline LF", "SET a 1\n", [][]string{{"SET", "a", "1"}}},
		{"inline extra spaces", "  GET   a  \r\n", [][]string{{"GET", "a"}}},
		{"blank lines skipped", "\r\n\n  \nPING\n", [][]string{{"PING"}}},
		{"inline then array", "PING\n*1\r\n$4\r\nPING\r\n", [][]string{{"PING"}, {"PING"}}},
		{"no input", "", nil},
	}

	for _, tt := range tests {
		// whole input, then 1 byte per Read: framing must not care
		for _, split := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/split=%v", tt.name, split), func(t *testing.T) {
				var r io.Reader = strings.NewReader(tt.input)
				if split {
					r = iotest.OneByteReader(r)
				}
				got, err := readAll(r)
				if err != io.EOF {
					t.Fatalf("final error = %v; want io.EOF", err)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("got %q; want %q", got, tt.want)
				}
			})
		}
	}
}

func TestReadCommandErrors(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr error
	}{
		{"truncated array", "*2\r\n$3\r\nGET\r\n", io.ErrUnexpectedEOF},
		{"truncated value", "*1\r\n$4\r\nPI", io.ErrUnexpectedEOF},
		{"truncated header", "*1\r\n$4", io.ErrUnexpectedEOF},
		{"inline without newline", "PING", io.ErrUnexpectedEOF},
		{"bad array length", "*x\r\n", resp.ErrProtocol},
		{"negative array length", "*-1\r\n", resp.ErrProtocol},
		{"too many args", "*1048577\r\n", resp.ErrProtocol},
		{"not a bulk string", "*1\r\n:4\r\n", resp.ErrProtocol},
		{"null bulk string", "*1\r\n$-1\r\n", resp.ErrProtocol},
		{"value too large", "*1\r\n$536870913\r\n", resp.ErrProtocol},
		{"header without CR", "*1\n$4\r\nPING\r\n", resp.ErrProtocol},
		{"value without CRLF", "*1\r\n$4\r\nPINGxx", resp.ErrProtocol},
		{"line too long", strings.Repeat("a", 70_000) + "\n", resp.ErrProtocol},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readAll(strings.NewReader(tt.input))
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v; want %v", err, tt.wantErr)
			}
		})
	}
}

// encode builds a RESP array, as redis-cli would
func encode(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	return b.String()
}

// any args survive encode -> parse
func FuzzRoundTrip(f *testing.F) {
	f.Add("SET", "hello world")
	f.Add("", "\r\n")
	f.Fuzz(func(t *testing.T, a, b string) {
		got, err := readAll(strings.NewReader(encode(a, b)))
		if err != io.EOF {
			t.Fatalf("error = %v", err)
		}
		if want := [][]string{{a, b}}; !reflect.DeepEqual(got, want) {
			t.Errorf("got %q; want %q", got, want)
		}
	})
}

// random bytes: never panic, only known errors
func FuzzReader(f *testing.F) {
	f.Add([]byte("*1\r\n$4\r\nPING\r\n"))
	f.Add([]byte("SET a 1\n"))
	f.Add([]byte("*2\r\n$3\r\nGET\r\n$-1\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, err := readAll(strings.NewReader(string(data)))
		if err != io.EOF && err != io.ErrUnexpectedEOF && !errors.Is(err, resp.ErrProtocol) {
			t.Errorf("unexpected error type: %v", err)
		}
	})
}
