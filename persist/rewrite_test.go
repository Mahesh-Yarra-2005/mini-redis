package persist_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mini-redis/persist"
)

func openTestAOF(t *testing.T, content string) (string, *persist.AOF) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := persist.OpenAOF(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, a
}

func TestRewriteReplacesLog(t *testing.T) {
	path, a := openTestAOF(t, "old-old-old")
	a.Append([]byte("-pending"))
	if err := a.Rewrite(path, writeString("compact")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "compact" {
		t.Errorf("after rewrite = %q; want compact", got)
	}
	if got := a.End(); got != int64(len("compact")) {
		t.Errorf("End = %d; want %d", got, len("compact"))
	}
	// appends now land in the new file
	a.Append([]byte("+new"))
	if err := a.SyncUpTo(a.End()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "compact+new" {
		t.Errorf("after append = %q; want compact+new", got)
	}
	a.Close()
	assertOnlyFile(t, filepath.Dir(path), "appendonly.aof")
}

// failure before the rename: old log untouched and still live
func TestRewriteFailureKeepsOldLog(t *testing.T) {
	boom := errors.New("injected")
	for _, step := range []string{"write", "synced", "rename"} {
		t.Run(step, func(t *testing.T) {
			path, a := openTestAOF(t, "old")
			write := writeString("new")
			if step == "write" {
				write = func(w io.Writer) error { io.WriteString(w, "ne"); return boom }
			} else {
				persist.SetRewriteHook(func(s string) error {
					if s == step {
						return boom
					}
					return nil
				})
				defer persist.SetRewriteHook(nil)
			}

			if err := a.Rewrite(path, write); !errors.Is(err, boom) {
				t.Fatalf("Rewrite error = %v; want %v", err, boom)
			}
			a.Append([]byte("+more"))
			if err := a.Flush(); err != nil {
				t.Fatalf("log broken after failed rewrite: %v", err)
			}
			if got := readFile(t, path); got != "old+more" {
				t.Errorf("log = %q; want old+more (old file still live)", got)
			}
			a.Close()
			assertOnlyFile(t, filepath.Dir(path), "appendonly.aof")
		})
	}
}
