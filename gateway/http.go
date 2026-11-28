package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"mini-redis/resp"
)

const (
	maxBodyBytes = 8192
	maxArgs      = 6
	maxArgBytes  = 1024
)

var allowedCommands = map[string]bool{
	"PING":    true,
	"GET":     true,
	"SET":     true,
	"DEL":     true,
	"EXPIRE":  true,
	"PEXPIRE": true,
	"TTL":     true,
	"PTTL":    true,
	"PERSIST": true,
	"INFO":    true,
	"STATS":   true,
}

// Config configures the HTTP gateway handler.
type Config struct {
	Pool           *Pool
	AllowedOrigins []string
	RateLimitRPS   float64
	RateLimitBurst float64
}

type cmdRequest struct {
	Args []string `json:"args"`
}

type cmdResponse struct {
	Reply    any    `json:"reply"`
	Type     string `json:"type"`
	Wire     string `json:"wire"`
	EngineUs int64  `json:"engine_us"`
}

type infoResponse struct {
	Sections map[string]map[string]string `json:"sections"`
	Raw      string                       `json:"raw"`
	EngineUs int64                        `json:"engine_us"`
}

type bucket struct {
	tokens   float64
	lastSeen time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	rps     float64
	burst   float64
	clients map[string]*bucket
}

func newRateLimiter(rps, burst float64) *rateLimiter {
	if rps <= 0 {
		rps = 20
	}
	if burst <= 0 {
		burst = 40
	}
	return &rateLimiter{
		rps:     rps,
		burst:   burst,
		clients: make(map[string]*bucket),
	}
}

func (rl *rateLimiter) allow(ip string) bool {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	// Evict stale entries occasionally to bound memory on small VMs.
	if len(rl.clients) > 1000 {
		for k, b := range rl.clients {
			if now.Sub(b.lastSeen) > 5*time.Minute {
				delete(rl.clients, k)
			}
		}
	}

	b, ok := rl.clients[ip]
	if !ok {
		rl.clients[ip] = &bucket{tokens: rl.burst - 1, lastSeen: now}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	b.tokens += elapsed * rl.rps
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	b.lastSeen = now

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// NewHandler returns an http.Handler exposing /health, /api/cmd, and /api/info.
func NewHandler(cfg Config) http.Handler {
	limiter := newRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst)
	allowedOrigins := make(map[string]bool, len(cfg.AllowedOrigins))
	allowAll := false
	for _, o := range cfg.AllowedOrigins {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if o == "*" {
			allowAll = true
		}
		allowedOrigins[o] = true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		reply, _, dur, err := cfg.Pool.Do(r.Context(), "PING")
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status": "unavailable",
				"error":  err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "ok",
			"reply":     fmt.Sprint(reply),
			"pool_size": cfg.Pool.Size(),
			"engine_us": dur.Microseconds(),
		})
	})

	mux.HandleFunc("POST /api/cmd", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		var req cmdRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		if err := validateArgs(req.Args); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}

		reply, wire, dur, err := cfg.Pool.Do(r.Context(), req.Args...)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}

		val, kind := formatReply(reply)
		writeJSON(w, http.StatusOK, cmdResponse{
			Reply:    val,
			Type:     kind,
			Wire:     string(wire),
			EngineUs: dur.Microseconds(),
		})
	})

	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) {
		reply, _, dur, err := cfg.Pool.Do(r.Context(), "INFO")
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		raw, ok := reply.(resp.BulkString)
		if !ok {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unexpected INFO reply type"})
			return
		}
		writeJSON(w, http.StatusOK, infoResponse{
			Sections: parseInfo(string(raw)),
			Raw:      string(raw),
			EngineUs: dur.Microseconds(),
		})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")

		origin := r.Header.Get("Origin")
		if origin != "" {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if allowedOrigins[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if r.URL.Path != "/health" && !limiter.allow(clientIP(r)) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
			return
		}

		mux.ServeHTTP(w, r)
	})
}

func validateArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("empty command")
	}
	if len(args) > maxArgs {
		return fmt.Errorf("too many arguments (max %d)", maxArgs)
	}
	cmd := strings.ToUpper(args[0])
	if !allowedCommands[cmd] {
		return fmt.Errorf("command %q is not allowed in public playground", cmd)
	}
	for _, a := range args {
		if len(a) > maxArgBytes {
			return fmt.Errorf("argument exceeds %d bytes", maxArgBytes)
		}
	}
	return nil
}

func formatReply(r resp.Reply) (any, string) {
	switch v := r.(type) {
	case resp.SimpleString:
		return string(v), "simple_string"
	case resp.Error:
		return string(v), "error"
	case resp.Integer:
		return int64(v), "integer"
	case resp.BulkString:
		return string(v), "bulk_string"
	case resp.NullBulk:
		return nil, "null_bulk"
	default:
		return fmt.Sprint(r), "unknown"
	}
}

func parseInfo(raw string) map[string]map[string]string {
	sections := make(map[string]map[string]string)
	current := "General"
	for line := range strings.SplitSeq(raw, "\r\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") {
			current = strings.TrimSpace(strings.TrimPrefix(line, "# "))
			if sections[current] == nil {
				sections[current] = make(map[string]string)
			}
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			if sections[current] == nil {
				sections[current] = make(map[string]string)
			}
			sections[current][k] = v
		}
	}
	return sections
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
