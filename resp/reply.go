package resp

import (
	"fmt"
	"strconv"
	"strings"
)

// Reply is a value sent back to a client.
// Unexported method: only this package's types qualify.
type Reply interface {
	appendTo(b []byte) []byte
}

type (
	SimpleString string // +OK
	Error        string // -ERR ...
	Integer      int64  // :1
	BulkString   string // $5 hello, any bytes
	NullBulk     struct{}
)

// one-line types: CR/LF inside would end reply early
var lineSafe = strings.NewReplacer("\r", " ", "\n", " ")

func (s SimpleString) appendTo(b []byte) []byte {
	return append(append(append(b, '+'), lineSafe.Replace(string(s))...), "\r\n"...)
}

func (e Error) appendTo(b []byte) []byte {
	return append(append(append(b, '-'), lineSafe.Replace(string(e))...), "\r\n"...)
}

func (n Integer) appendTo(b []byte) []byte {
	return append(strconv.AppendInt(append(b, ':'), int64(n), 10), "\r\n"...)
}

func (s BulkString) appendTo(b []byte) []byte {
	return appendBulk(b, string(s))
}

func (NullBulk) appendTo(b []byte) []byte {
	return append(b, "$-1\r\n"...)
}

func appendBulk(b []byte, s string) []byte {
	b = strconv.AppendInt(append(b, '$'), int64(len(s)), 10)
	return append(append(append(b, "\r\n"...), s...), "\r\n"...)
}

// Append encodes r onto b; reuse b to avoid allocs.
func Append(b []byte, r Reply) []byte {
	return r.appendTo(b)
}

// AppendArray encodes args as a command, as clients send it.
func AppendArray(b []byte, args ...string) []byte {
	b = strconv.AppendInt(append(b, '*'), int64(len(args)), 10)
	b = append(b, "\r\n"...)
	for _, a := range args {
		b = appendBulk(b, a)
	}
	return b
}

// ReadReply reads one server reply. Used by clients and tests.
func (r *Reader) ReadReply() (Reply, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	if len(line) < 2 || line[len(line)-1] != '\r' {
		return nil, fmt.Errorf("%w: bad reply line %q", ErrProtocol, line)
	}
	body := string(line[1 : len(line)-1])
	switch line[0] {
	case '+':
		return SimpleString(body), nil
	case '-':
		return Error(body), nil
	case ':':
		n, err := strconv.ParseInt(body, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: bad integer %q", ErrProtocol, body)
		}
		return Integer(n), nil
	case '$':
		if body == "-1" {
			return NullBulk{}, nil
		}
		v, err := r.readBulk(line)
		if err != nil {
			return nil, err
		}
		return BulkString(v), nil
	}
	return nil, fmt.Errorf("%w: unknown reply type %q", ErrProtocol, line[0])
}
