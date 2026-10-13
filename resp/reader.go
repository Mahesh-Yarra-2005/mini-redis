// Package resp reads client commands sent as RESP arrays or inline text.
package resp

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// limits match real Redis
const (
	maxLine = 64 * 1024 // inline command or header line
	maxArgs = 1024 * 1024
	maxBulk = 512 * 1024 * 1024
)

// ErrProtocol wraps every malformed-input error.
var ErrProtocol = errors.New("protocol error")

type Reader struct {
	br     *bufio.Reader
	src    *countingReader
	strict bool // arrays only: for log files, not clients
}

// countingReader tracks bytes pulled from the source.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func NewReader(r io.Reader) *Reader {
	src := &countingReader{r: r}
	// buffer size = max line: longer line -> ErrBufferFull
	return &Reader{br: bufio.NewReaderSize(src, maxLine), src: src}
}

// NewStrictReader accepts only RESP arrays. For log files:
// stale bytes after power loss must not parse as inline commands.
func NewStrictReader(r io.Reader) *Reader {
	rd := NewReader(r)
	rd.strict = true
	return rd
}

// Offset is bytes consumed by complete commands so far.
// Pulled minus read-ahead still sitting in the buffer.
func (r *Reader) Offset() int64 {
	return r.src.n - int64(r.br.Buffered())
}

// ReadCommand returns the next command's arguments.
// io.EOF only when stream ends cleanly between commands.
func (r *Reader) ReadCommand() ([]string, error) {
	for {
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if len(line) > 0 && line[0] == '*' {
			args, err := r.readArray(line)
			if err != nil || len(args) > 0 {
				return args, err
			}
			continue // *0: nothing to run
		}
		if r.strict {
			return nil, fmt.Errorf("%w: expected '*', got %q", ErrProtocol, line)
		}
		if args := strings.Fields(string(line)); len(args) > 0 {
			return args, nil
		}
		// blank inline line: skip, like Redis
	}
}

// readLine returns bytes before '\n', CR kept.
// Slice points into buffer: valid only until next read.
func (r *Reader) readLine() ([]byte, error) {
	line, err := r.br.ReadSlice('\n')
	switch {
	case err == nil:
		return line[:len(line)-1], nil
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, fmt.Errorf("%w: line longer than %d bytes", ErrProtocol, maxLine)
	case err == io.EOF && len(line) > 0:
		return nil, io.ErrUnexpectedEOF
	default:
		return nil, err
	}
}

// readArray reads n bulk strings after a "*<n>" header.
func (r *Reader) readArray(header []byte) ([]string, error) {
	n, err := parseLength(header, '*', maxArgs)
	if err != nil {
		return nil, err
	}
	// cap prealloc: n untrusted until bytes arrive
	args := make([]string, 0, min(n, 64))
	for range n {
		line, err := r.readLine()
		if err != nil {
			return nil, midCommand(err)
		}
		arg, err := r.readBulk(line)
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
	}
	return args, nil
}

// readBulk reads the value after a "$<n>" header.
func (r *Reader) readBulk(header []byte) (string, error) {
	size, err := parseLength(header, '$', maxBulk)
	if err != nil {
		return "", err
	}
	// length-prefixed: read exact bytes, so value may hold any byte
	buf := make([]byte, size+2)
	if _, err := io.ReadFull(r.br, buf); err != nil {
		return "", midCommand(err)
	}
	if buf[size] != '\r' || buf[size+1] != '\n' {
		return "", fmt.Errorf("%w: bulk string not terminated by CRLF", ErrProtocol)
	}
	return string(buf[:size]), nil
}

// Buffered reports bytes already received but not yet parsed.
// 0 -> no pipelined command waiting.
func (r *Reader) Buffered() int {
	return r.br.Buffered()
}

// parseLength parses "<prefix><n>\r" with 0 <= n <= limit.
func parseLength(line []byte, prefix byte, limit int) (int, error) {
	if len(line) < 3 || line[0] != prefix || line[len(line)-1] != '\r' {
		return 0, fmt.Errorf("%w: expected '%c<length>\\r\\n', got %q", ErrProtocol, prefix, line)
	}
	digits := line[1 : len(line)-1]
	n, err := strconv.Atoi(string(digits))
	if err != nil || n < 0 || n > limit {
		return 0, fmt.Errorf("%w: invalid length %q", ErrProtocol, digits)
	}
	return n, nil
}

// EOF inside a command is never clean
func midCommand(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
