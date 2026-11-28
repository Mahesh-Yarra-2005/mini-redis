package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mini-redis/gateway"
)

func main() {
	miniAddr := envOr("MINIREDIS_ADDR", "127.0.0.1:8080")
	listenAddr := envOr("GATEWAY_ADDR", ":8081")
	pass := os.Getenv("MINIREDIS_PASSWORD")

	poolSize := 16
	if raw := os.Getenv("GATEWAY_POOL_SIZE"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			poolSize = n
		}
	}

	origins := []string{"http://localhost:5173", "http://localhost:3000"}
	if raw := os.Getenv("CORS_ORIGIN"); raw != "" {
		origins = append(origins, strings.Split(raw, ",")...)
	}

	pool, err := gateway.NewPool(miniAddr, pass, poolSize)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway pool init:", err)
		os.Exit(1)
	}
	defer pool.Close()

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           gateway.NewHandler(gateway.Config{Pool: pool, AllowedOrigins: origins}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		fmt.Printf("Gateway listening on %s -> MiniRedis %s (pool=%d)\n", listenAddr, miniAddr, poolSize)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "gateway listen:", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	fmt.Println("Gateway shutting down...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
