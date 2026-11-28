package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestHandler(t *testing.T, rps, burst float64) (http.Handler, func()) {
	t.Helper()
	srv, ln := startTestMiniRedis(t, "127.0.0.1:0", "pw")
	pool, err := NewPool(ln.Addr().String(), "pw", 4)
	if err != nil {
		srv.Shutdown()
		t.Fatalf("NewPool: %v", err)
	}
	h := NewHandler(Config{
		Pool:           pool,
		AllowedOrigins: []string{"https://playground.example.com"},
		RateLimitRPS:   rps,
		RateLimitBurst: burst,
	})
	return h, func() {
		pool.Close()
		srv.Shutdown()
	}
}

func TestHealthAndInfo(t *testing.T) {
	h, cleanup := newTestHandler(t, 50, 50)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health status = %d; want 200", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/info", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/info status = %d; want 200", rec.Code)
	}
	var info infoResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode info: %v", err)
	}
	if info.Sections["Server"]["redis_version"] != "mini-redis-1.0" {
		t.Fatalf("unexpected Server section: %+v", info.Sections["Server"])
	}
}

func TestCommandPlaygroundAndSecurityGuardrails(t *testing.T) {
	h, cleanup := newTestHandler(t, 50, 50)
	defer cleanup()

	doCmd := func(args []string, origin string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(cmdRequest{Args: args})
		req := httptest.NewRequest(http.MethodPost, "/api/cmd", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// SET + CORS check
	rec := doCmd([]string{"SET", "lang", "go", "EX", "30"}, "https://playground.example.com")
	if rec.Code != http.StatusOK {
		t.Fatalf("SET status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://playground.example.com" {
		t.Fatalf("CORS Allow-Origin = %q", got)
	}

	// Disallowed origin must not receive Allow-Origin
	rec = doCmd([]string{"GET", "lang"}, "https://evil.example.com")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected CORS header for evil origin: %q", got)
	}

	// Blocked dangerous commands
	for _, blocked := range [][]string{
		{"AUTH", "pw"},
		{"SAVE"},
		{"BGREWRITEAOF"},
		{"FLUSHALL"},
	} {
		rec = doCmd(blocked, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("command %v status = %d; want 403", blocked, rec.Code)
		}
	}

	// Oversized argument blocked
	rec = doCmd([]string{"SET", "big", strings.Repeat("a", maxArgBytes+1)}, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("oversized value status = %d; want 403", rec.Code)
	}
}

func TestRateLimitEnforced(t *testing.T) {
	h, cleanup := newTestHandler(t, 1, 2)
	defer cleanup()

	for i := range 3 {
		body, _ := json.Marshal(cmdRequest{Args: []string{"PING"}})
		req := httptest.NewRequest(http.MethodPost, "/api/cmd", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if i < 2 && rec.Code != http.StatusOK {
			t.Fatalf("req %d status = %d; want 200", i, rec.Code)
		}
		if i == 2 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("req %d status = %d; want 429", i, rec.Code)
		}
	}
}
