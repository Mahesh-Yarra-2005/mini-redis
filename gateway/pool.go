package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"mini-redis/resp"
)

var (
	// ErrPoolClosed is returned when Do is called after Close.
	ErrPoolClosed = errors.New("gateway: pool closed")
	// ErrEmptyCommand is returned when Do receives zero arguments.
	ErrEmptyCommand = errors.New("gateway: empty command")
)

const (
	defaultDialTimeout = 3 * time.Second
	defaultIOTimeout   = 3 * time.Second
)

type pooledConn struct {
	netConn net.Conn
	reader  *resp.Reader
}

func (c *pooledConn) close() {
	if c != nil && c.netConn != nil {
		_ = c.netConn.Close()
	}
}

func (c *pooledConn) exec(wire []byte, timeout time.Duration) (resp.Reply, time.Duration, error) {
	if err := c.netConn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, 0, err
	}
	defer c.netConn.SetDeadline(time.Time{})

	start := time.Now()
	if _, err := c.netConn.Write(wire); err != nil {
		return nil, 0, err
	}
	reply, err := c.reader.ReadReply()
	elapsed := time.Since(start)
	if err != nil {
		return nil, 0, err
	}
	return reply, elapsed, nil
}

// Pool maintains a bounded set of pre-authenticated TCP connections to MiniRedis.
type Pool struct {
	addr        string
	password    string
	size        int
	dialTimeout time.Duration
	ioTimeout   time.Duration

	sem  chan struct{}
	idle chan *pooledConn

	mu     sync.Mutex
	closed bool
}

// NewPool creates a connection pool and pre-warms up to size connections.
// If MiniRedis is still starting up, remaining connections dial lazily on demand.
func NewPool(addr, password string, size int) (*Pool, error) {
	if size < 1 {
		size = 16
	}
	p := &Pool{
		addr:        addr,
		password:    password,
		size:        size,
		dialTimeout: defaultDialTimeout,
		ioTimeout:   defaultIOTimeout,
		sem:         make(chan struct{}, size),
		idle:        make(chan *pooledConn, size),
	}
	for range size {
		p.sem <- struct{}{}
	}

	// Best-effort pre-warm so the first user request pays zero TCP/AUTH latency.
	ctx, cancel := context.WithTimeout(context.Background(), p.dialTimeout)
	defer cancel()
	for range size {
		c, err := p.dial(ctx)
		if err != nil {
			break
		}
		p.idle <- c
	}
	return p, nil
}

// Size returns the configured maximum number of pooled connections.
func (p *Pool) Size() int {
	return p.size
}

func (p *Pool) dial(ctx context.Context) (*pooledConn, error) {
	d := net.Dialer{Timeout: p.dialTimeout}
	nc, err := d.DialContext(ctx, "tcp", p.addr)
	if err != nil {
		return nil, err
	}
	c := &pooledConn{
		netConn: nc,
		reader:  resp.NewReader(nc),
	}
	if p.password != "" {
		authWire := resp.AppendArray(nil, "AUTH", p.password)
		reply, _, err := c.exec(authWire, p.ioTimeout)
		if err != nil {
			c.close()
			return nil, fmt.Errorf("gateway: auth failed: %w", err)
		}
		if e, ok := reply.(resp.Error); ok {
			c.close()
			return nil, fmt.Errorf("gateway: auth rejected: %s", e)
		}
	}
	return c, nil
}

// Do sends one RESP command using a pooled connection and returns the reply,
// the raw RESP wire bytes sent, and the server execution duration.
func (p *Pool) Do(ctx context.Context, args ...string) (resp.Reply, []byte, time.Duration, error) {
	if len(args) == 0 {
		return nil, nil, 0, ErrEmptyCommand
	}

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil, nil, 0, ErrPoolClosed
	}

	select {
	case <-p.sem:
	case <-ctx.Done():
		return nil, nil, 0, ctx.Err()
	}
	defer func() {
		p.sem <- struct{}{}
	}()

	wire := resp.AppendArray(nil, args...)

	var c *pooledConn
	select {
	case c = <-p.idle:
	default:
		var err error
		c, err = p.dial(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
	}

	reply, dur, err := c.exec(wire, p.ioTimeout)
	if err != nil {
		// Stale socket (e.g. server restarted): replace once and retry.
		c.close()
		fresh, dialErr := p.dial(ctx)
		if dialErr != nil {
			return nil, nil, 0, err
		}
		reply, dur, err = fresh.exec(wire, p.ioTimeout)
		if err != nil {
			fresh.close()
			return nil, nil, 0, err
		}
		c = fresh
	}

	p.mu.Lock()
	isClosed := p.closed
	p.mu.Unlock()
	if isClosed {
		c.close()
	} else {
		select {
		case p.idle <- c:
		default:
			c.close()
		}
	}

	return reply, wire, dur, nil
}

// Close shuts down the pool and closes all idle connections.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()

	for {
		select {
		case c := <-p.idle:
			c.close()
		default:
			return
		}
	}
}
