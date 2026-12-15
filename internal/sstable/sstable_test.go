package sstable

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/skiplist"
)

func build(t *testing.T, n, bits int) (string, uint64) {
	path := filepath.Join(t.TempDir(), "t.sst")
	w, err := NewWriter(path, 512, bits)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := w.Add(skiplist.Entry{Key: []byte(fmt.Sprintf("key%06d", i*2)), Value: []byte(fmt.Sprintf("value-%d", i)), Deleted: i%11 == 0}); err != nil {
			t.Fatal(err)
		}
	}
	size, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	return path, size
}

func TestGetEveryKeyAndMisses(t *testing.T) {
	for _, bits := range []int{0, 10} {
		path, size := build(t, 3000, bits)
		if info, _ := os.Stat(path); uint64(info.Size()) != size {
			t.Fatalf("reported size %d, file is %d", size, info.Size())
		}
		r, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var c Counters
		for i := 0; i < 3000; i++ {
			e, ok, err := r.Get([]byte(fmt.Sprintf("key%06d", i*2)), &c)
			if err != nil || !ok || string(e.Value) != fmt.Sprintf("value-%d", i) || e.Deleted != (i%11 == 0) {
				t.Fatalf("bits=%d key %d: %q %v %v", bits, i, e.Value, ok, err)
			}
		}
		if c.BlockReads != 3000 || c.FilterNegatives != 0 {
			t.Fatalf("bits=%d: %+v", bits, c)
		}
		c = Counters{}
		for i := 0; i < 3000; i++ { // odd keys fall between stored ones; plus keys past both ends
			for _, k := range []string{fmt.Sprintf("key%06d", i*2+1), "a", "z"} {
				if _, ok, err := r.Get([]byte(k), &c); ok || err != nil {
					t.Fatalf("found missing key %s", k)
				}
			}
		}
		if bits == 0 && c.FilterNegatives != 0 {
			t.Fatal("no filter, yet filter negatives")
		}
		if bits == 10 && (c.FilterNegatives < 8500 || c.BlockReads > 500) {
			t.Fatalf("filter barely helped: %+v", c)
		}
		if r.Entries != 3000 {
			t.Fatalf("entries %d", r.Entries)
		}
		r.Close()
	}
}

func TestIteratorVisitsEverythingInOrder(t *testing.T) {
	path, _ := build(t, 2500, 10)
	r, _ := Open(path)
	defer r.Close()
	it, n := r.Iter(), 0
	for it.Next() {
		if string(it.Entry.Key) != fmt.Sprintf("key%06d", n*2) {
			t.Fatalf("position %d: %s", n, it.Entry.Key)
		}
		n++
	}
	if n != 2500 || it.Err != nil {
		t.Fatalf("visited %d, err %v", n, it.Err)
	}
}

func TestOutOfOrderKeysAreRejected(t *testing.T) {
	w, _ := NewWriter(filepath.Join(t.TempDir(), "t.sst"), 512, 0)
	w.Add(skiplist.Entry{Key: []byte("b")})
	if w.Add(skiplist.Entry{Key: []byte("a")}) == nil || w.Add(skiplist.Entry{Key: []byte("b")}) == nil {
		t.Fatal("accepted keys out of order")
	}
}

func TestCorruptionIsDetected(t *testing.T) {
	path, _ := build(t, 2000, 10)
	data, _ := os.ReadFile(path)
	bad := append([]byte(nil), data...)
	bad[100] ^= 0xff // inside the first data block
	os.WriteFile(path, bad, 0o644)
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Get([]byte("key000000"), &Counters{}); err != ErrCorrupt {
		t.Fatalf("flipped byte in a block: err = %v", err)
	}
	r.Close()
	os.WriteFile(path, data[:len(data)-7], 0o644) // truncated footer
	if _, err := Open(path); err != ErrCorrupt {
		t.Fatalf("truncated file: err = %v", err)
	}
}
