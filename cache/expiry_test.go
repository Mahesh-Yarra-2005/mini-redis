package cache_test

import (
	"context"
	"testing"
	"time"
)

// 1000 dead + 1000 no-TTL + 1000 live-TTL: sweep removes only dead
func TestDeleteExpiredRemovesOnlyDead(t *testing.T) {
	c, clk := newTTLCache(3000)
	keys := makeKeys(3000)
	for i, k := range keys {
		switch i % 3 {
		case 0:
			c.SetWithExpiry(k, k, clk.Now().Add(time.Second))
		case 1:
			c.Set(k, k)
		case 2:
			c.SetWithExpiry(k, k, clk.Now().Add(time.Hour))
		}
	}
	clk.Advance(2 * time.Second)

	// cursor scan: one pass over 2000 TTL keys = 100 rounds of 20
	rounds := 0
	for ; c.Len() > 2000 && rounds < 1000; rounds++ {
		c.DeleteExpired(20)
	}
	if got := c.Len(); got != 2000 {
		t.Fatalf("Len = %d; want 2000 (all dead gone, all live kept)", got)
	}
	if rounds > 100 {
		t.Errorf("took %d rounds; one pass should need at most 100", rounds)
	}
	for i, k := range keys {
		if _, ok := c.Get(k); ok != (i%3 != 0) {
			t.Errorf("Get(%q) ok = %v; want %v", k, ok, i%3 != 0)
		}
	}
	if err := c.CheckInvariants(); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteExpiredReportsSample(t *testing.T) {
	c, clk := newTTLCache(100)
	if d, s := c.DeleteExpired(20); d != 0 || s != 0 {
		t.Errorf("empty cache: deleted %d, sampled %d; want 0, 0", d, s)
	}
	for _, k := range makeKeys(5) {
		c.SetWithExpiry(k, k, clk.Now().Add(time.Second))
	}
	c.Set("plain", "1") // no TTL: never sampled
	clk.Advance(2 * time.Second)
	if d, s := c.DeleteExpired(20); d != 5 || s != 5 {
		t.Errorf("deleted %d, sampled %d; want 5, 5", d, s)
	}
}

// Redis rule: repeat while >25% dead, capped rounds per tick
func TestExpireCycle(t *testing.T) {
	c, clk := newTTLCache(2000)
	for _, k := range makeKeys(1000) {
		c.SetWithExpiry(k, k, clk.Now().Add(time.Second))
	}

	if got := c.ExpireCycle(); got != 0 {
		t.Errorf("nothing dead: cycle deleted %d; want 0", got)
	}
	clk.Advance(2 * time.Second)
	// all dead: every round >25%, so runs to cap: 16 rounds x 20
	if got := c.ExpireCycle(); got != 320 {
		t.Errorf("all dead: cycle deleted %d; want 320 (16 rounds x 20)", got)
	}
}

// real ticker, fake clock: sweeper clears dead keys nobody reads
func TestRunExpiry(t *testing.T) {
	c, clk := newTTLCache(100)
	for _, k := range makeKeys(50) {
		c.SetWithExpiry(k, k, clk.Now().Add(time.Second))
	}
	c.Set("plain", "1")
	clk.Advance(2 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.RunExpiry(ctx, time.Millisecond)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for c.Len() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := c.Len(); got != 1 {
		t.Errorf("Len = %d after sweeping; want 1", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunExpiry did not return after cancel: goroutine leak")
	}
}
