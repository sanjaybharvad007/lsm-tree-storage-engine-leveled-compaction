package skiplist

import (
	"bytes"
	"fmt"
	"math/rand"
	"sort"
	"testing"
)

func TestMatchesAMapAndStaysSorted(t *testing.T) {
	l, model, rng := New(1), map[string]Entry{}, rand.New(rand.NewSource(2))
	for i := 0; i < 20000; i++ {
		k := fmt.Sprintf("k%04d", rng.Intn(3000))
		e := Entry{Key: []byte(k), Value: []byte(fmt.Sprint(i)), Deleted: rng.Intn(10) == 0}
		l.Set(e)
		model[k] = e
	}
	if l.Len() != len(model) {
		t.Fatalf("len %d, want %d", l.Len(), len(model))
	}
	all := l.All()
	if !sort.SliceIsSorted(all, func(i, j int) bool { return bytes.Compare(all[i].Key, all[j].Key) < 0 }) {
		t.Fatal("not sorted")
	}
	for k, want := range model {
		got, ok := l.Get([]byte(k))
		if !ok || !bytes.Equal(got.Value, want.Value) || got.Deleted != want.Deleted {
			t.Fatalf("%s: got %v %v", k, got, ok)
		}
	}
	if _, ok := l.Get([]byte("missing")); ok {
		t.Fatal("found a key that was never set")
	}
}

func TestBytesTracksReplacement(t *testing.T) {
	l := New(1)
	l.Set(Entry{Key: []byte("a"), Value: make([]byte, 100)})
	before := l.Bytes()
	l.Set(Entry{Key: []byte("a"), Value: make([]byte, 10)})
	if l.Bytes() != before-90 || l.Len() != 1 {
		t.Fatalf("bytes %d -> %d, len %d", before, l.Bytes(), l.Len())
	}
}
