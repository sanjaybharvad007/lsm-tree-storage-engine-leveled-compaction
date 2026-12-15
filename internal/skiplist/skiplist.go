// Package skiplist is the in-memory sorted table (the memtable).
package skiplist

import (
	"bytes"
	"math/rand"
)

const maxHeight = 16

// Entry is one key with its value, or a tombstone marking a deletion.
type Entry struct {
	Key, Value []byte
	Deleted    bool
}

type node struct {
	Entry
	next []*node
}

// List keeps entries sorted by key. Writing a key again replaces it.
type List struct {
	head  *node
	rng   *rand.Rand
	count int
	bytes int
}

func New(seed int64) *List {
	return &List{head: &node{next: make([]*node, maxHeight)}, rng: rand.New(rand.NewSource(seed))}
}

func (l *List) Len() int   { return l.count }
func (l *List) Bytes() int { return l.bytes }

// find fills prev with the last node before key on every level and returns
// the first node whose key is >= key.
func (l *List) find(key []byte, prev *[maxHeight]*node) *node {
	x := l.head
	for i := maxHeight - 1; i >= 0; i-- {
		for x.next[i] != nil && bytes.Compare(x.next[i].Key, key) < 0 {
			x = x.next[i]
		}
		if prev != nil {
			prev[i] = x
		}
	}
	return x.next[0]
}

// Set inserts or replaces a key.
func (l *List) Set(e Entry) {
	var prev [maxHeight]*node
	if n := l.find(e.Key, &prev); n != nil && bytes.Equal(n.Key, e.Key) {
		l.bytes += len(e.Value) - len(n.Value)
		n.Value, n.Deleted = e.Value, e.Deleted
		return
	}
	h := 1
	for h < maxHeight && l.rng.Intn(4) == 0 {
		h++
	}
	n := &node{Entry: e, next: make([]*node, h)}
	for i := 0; i < h; i++ {
		n.next[i] = prev[i].next[i]
		prev[i].next[i] = n
	}
	l.count++
	l.bytes += len(e.Key) + len(e.Value) + 24
}

// Get returns the entry for key, if present (it may be a tombstone).
func (l *List) Get(key []byte) (Entry, bool) {
	if n := l.find(key, nil); n != nil && bytes.Equal(n.Key, key) {
		return n.Entry, true
	}
	return Entry{}, false
}

// All returns every entry in key order.
func (l *List) All() []Entry {
	out := make([]Entry, 0, l.count)
	for n := l.head.next[0]; n != nil; n = n.next[0] {
		out = append(out, n.Entry)
	}
	return out
}
