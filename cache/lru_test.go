package cache_test

import (
	"os"
	"path/filepath"
	"testing"

	"mini-redis/cache"
)

// one cache call run before checks
type step struct {
	op  string // "set", "get", "del"
	key string
	val string
}

func TestLRU(t *testing.T) {
	tests := []struct {
		name     string
		capacity int
		steps    []step
		present  map[string]string // key -> want value
		absent   []string
	}{
		{
			name:     "get after set",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}},
			present:  map[string]string{"a": "1"},
		},
		{
			name:     "missing key",
			capacity: 2,
			absent:   []string{"x"},
		},
		{
			name:     "overwrite updates value",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "a", "2"}},
			present:  map[string]string{"a": "2"},
		},
		{
			name:     "overwrite does not use a new slot",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "a", "2"}, {"set", "b", "1"}},
			present:  map[string]string{"a": "2", "b": "1"},
		},
		{
			name:     "evicts least recently used when full",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "b", "2"}, {"set", "c", "3"}},
			present:  map[string]string{"b": "2", "c": "3"},
			absent:   []string{"a"},
		},
		{
			name:     "get refreshes recency",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "b", "2"}, {"get", "a", ""}, {"set", "c", "3"}},
			present:  map[string]string{"a": "1", "c": "3"},
			absent:   []string{"b"},
		},
		{
			name:     "overwrite refreshes recency",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "b", "2"}, {"set", "a", "9"}, {"set", "c", "3"}},
			present:  map[string]string{"a": "9", "c": "3"},
			absent:   []string{"b"},
		},
		{
			name:     "del removes key",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"del", "a", ""}},
			absent:   []string{"a"},
		},
		{
			name:     "del frees a slot",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"set", "b", "2"}, {"del", "a", ""}, {"set", "c", "3"}},
			present:  map[string]string{"b": "2", "c": "3"},
		},
		{
			name:     "set after del",
			capacity: 2,
			steps:    []step{{"set", "a", "1"}, {"del", "a", ""}, {"set", "a", "2"}},
			present:  map[string]string{"a": "2"},
		},
		{
			name:     "capacity one",
			capacity: 1,
			steps:    []step{{"set", "a", "1"}, {"set", "b", "2"}},
			present:  map[string]string{"b": "2"},
			absent:   []string{"a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := cache.NewLRUCache(tt.capacity)
			for _, s := range tt.steps {
				switch s.op {
				case "set":
					c.Set(s.key, s.val)
				case "get":
					c.Get(s.key)
				case "del":
					c.Del(s.key)
				default:
					t.Fatalf("unknown op %q", s.op)
				}
			}
			for k, want := range tt.present {
				if got, ok := c.Get(k); !ok || got != want {
					t.Errorf("Get(%q) = %q, %v; want %q, true", k, got, ok, want)
				}
			}
			for _, k := range tt.absent {
				if got, ok := c.Get(k); ok {
					t.Errorf("Get(%q) = %q, true; want absent", k, got)
				}
			}
		})
	}
}

func TestDelReportsWhetherKeyExisted(t *testing.T) {
	c := cache.NewLRUCache(2)
	c.Set("a", "1")
	if !c.Del("a") {
		t.Error("Del of existing key = false; want true")
	}
	if c.Del("a") {
		t.Error("second Del = true; want false")
	}
}

func TestNewLRUCacheRejectsCapacityBelowOne(t *testing.T) {
	for _, capacity := range []int{0, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewLRUCache(%d) did not panic", capacity)
				}
			}()
			cache.NewLRUCache(capacity)
		}()
	}
}

func TestSnapshotWritesLeastRecentFirst(t *testing.T) {
	c := cache.NewLRUCache(3)
	c.Set("a", "1")
	c.Set("b", "2")
	c.Set("c", "3")
	c.Get("a") // recency now a, c, b

	path := filepath.Join(t.TempDir(), "dump.txt")
	if err := c.Snapshot(path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// replay order rebuilds same recency
	want := "SET b 2\nSET c 3\nSET a 1\n"
	if string(got) != want {
		t.Errorf("snapshot = %q; want %q", got, want)
	}
}
