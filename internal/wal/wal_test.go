package wal

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/skiplist"
)

func write(t *testing.T, path string, n int) {
	l, err := Open(path, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := l.Append(skiplist.Entry{Key: []byte(fmt.Sprintf("k%03d", i)), Value: []byte(fmt.Sprintf("value-%d", i)), Deleted: i%7 == 0}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func replay(t *testing.T, path string) []skiplist.Entry {
	var out []skiplist.Entry
	if _, err := Replay(path, func(e skiplist.Entry) {
		out = append(out, skiplist.Entry{Key: append([]byte(nil), e.Key...), Value: append([]byte(nil), e.Value...), Deleted: e.Deleted})
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")
	write(t, path, 100)
	got := replay(t, path)
	if len(got) != 100 {
		t.Fatalf("replayed %d", len(got))
	}
	for i, e := range got {
		if string(e.Key) != fmt.Sprintf("k%03d", i) || string(e.Value) != fmt.Sprintf("value-%d", i) || e.Deleted != (i%7 == 0) {
			t.Fatalf("record %d: %q %q %v", i, e.Key, e.Value, e.Deleted)
		}
	}
}

func TestTornTailIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")
	write(t, path, 50)
	info, _ := os.Stat(path)
	for _, cut := range []int64{1, 5, 9} { // inside the last record's value, payload and header
		if err := os.Truncate(path, info.Size()-cut); err != nil {
			t.Fatal(err)
		}
		if got := replay(t, path); len(got) != 49 {
			t.Fatalf("cut %d: replayed %d, want 49", cut, len(got))
		}
	}
}

func TestCorruptionStopsReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")
	write(t, path, 50)
	data, _ := os.ReadFile(path)
	data[len(data)/2] ^= 0xff
	os.WriteFile(path, data, 0o644)
	if got := replay(t, path); len(got) >= 50 || len(got) < 20 {
		t.Fatalf("replayed %d records past a corrupt byte in the middle", len(got))
	}
}

func TestResetAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	if n, err := Replay(filepath.Join(dir, "none.log"), func(skiplist.Entry) {}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	path := filepath.Join(dir, "wal.log")
	l, _ := Open(path, true)
	l.Append(skiplist.Entry{Key: []byte("a"), Value: []byte("1")})
	if err := l.Reset(); err != nil {
		t.Fatal(err)
	}
	l.Append(skiplist.Entry{Key: []byte("b"), Value: []byte("2")})
	l.Close()
	if got := replay(t, path); len(got) != 1 || string(got[0].Key) != "b" {
		t.Fatalf("after reset: %v", got)
	}
}
