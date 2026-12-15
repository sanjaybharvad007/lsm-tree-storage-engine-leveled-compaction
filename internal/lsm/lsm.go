// Package lsm is the storage engine: a log-structured merge tree.
//
// Writes go to the write-ahead log and an in-memory sorted table. When that
// table is full it is written out as an immutable sorted file. Files pile
// up, so they are merged in the background of the write path (compaction)
// according to one of three strategies:
//
//	leveled  level 0 holds fresh files that may overlap; each deeper level
//	         is one sorted run of non-overlapping files, ten times larger
//	         than the one above. Few files to check on a read; data is
//	         rewritten many times.
//	tiered   when a level collects Fanout files they are merged into one
//	         file on the next level. Data is rewritten once per level; more
//	         files to check on a read.
//	none     never merge.
package lsm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/skiplist"
	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/sstable"
	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/wal"
)

type Options struct {
	MemtableBytes   int    // flush the memtable at this size
	BlockBytes      int    // target size of a data block
	BloomBitsPerKey int    // 0 disables Bloom filters
	Strategy        string // "leveled", "tiered" or "none"
	SyncWAL         bool   // force every write to disk before returning
	L0Trigger       int    // leveled: merge level 0 when it has this many files
	BaseLevelBytes  uint64 // leveled: size limit of level 1
	LevelMultiplier uint64 // leveled: each level is this many times larger
	TargetFileBytes uint64 // leveled: split compaction output at this size
	Fanout          int    // tiered: files per level before they are merged
}

func DefaultOptions() Options {
	return Options{MemtableBytes: 1 << 20, BlockBytes: 4096, BloomBitsPerKey: 10, Strategy: "leveled",
		L0Trigger: 4, BaseLevelBytes: 8 << 20, LevelMultiplier: 10, TargetFileBytes: 2 << 20, Fanout: 4}
}

// Stats counts work done since the database was opened.
type Stats struct {
	UserBytes    uint64 // key and value bytes passed to Put and Delete
	WALBytes     uint64
	FlushBytes   uint64 // table bytes written by memtable flushes
	CompactBytes uint64 // table bytes written by compaction
	Flushes      int
	Compactions  int
	Gets         int64
	TablesProbed int64 // tables consulted by Get, including filter rejections
	sstable.Counters
}

// WriteAmplification is table bytes written per byte the user wrote.
func (s Stats) WriteAmplification() float64 {
	if s.UserBytes == 0 {
		return 0
	}
	return float64(s.FlushBytes+s.CompactBytes) / float64(s.UserBytes)
}

type table struct {
	Num      uint64 `json:"num"`
	Size     uint64 `json:"size"`
	Entries  int    `json:"entries"`
	Smallest []byte `json:"smallest"`
	Largest  []byte `json:"largest"`
	r        *sstable.Reader
}

type manifest struct {
	NextFile uint64     `json:"next_file"`
	Levels   [][]*table `json:"levels"`
}

type DB struct {
	dir    string
	opt    Options
	mem    *skiplist.List
	log    *wal.Log
	man    manifest
	cursor map[int][]byte // leveled: where the last compaction of each level stopped
	Stats  Stats
}

var ErrNotFound = errors.New("lsm: key not found")

func (db *DB) path(num uint64) string { return filepath.Join(db.dir, fmt.Sprintf("%06d.sst", num)) }

// Open opens or creates a database in dir, recovering from the manifest
// and the write-ahead log.
func Open(dir string, opt Options) (*DB, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	db := &DB{dir: dir, opt: opt, mem: skiplist.New(1), cursor: map[int][]byte{}}
	db.man.NextFile = 1
	if data, err := os.ReadFile(filepath.Join(dir, "MANIFEST")); err == nil {
		if err := json.Unmarshal(data, &db.man); err != nil {
			return nil, fmt.Errorf("lsm: manifest: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	live := map[string]bool{}
	for _, level := range db.man.Levels {
		for _, t := range level {
			r, err := sstable.Open(db.path(t.Num))
			if err != nil {
				return nil, fmt.Errorf("lsm: table %d: %w", t.Num, err)
			}
			t.r = r
			live[filepath.Base(db.path(t.Num))] = true
		}
	}
	// A crash during compaction can leave files the manifest never adopted.
	if names, err := filepath.Glob(filepath.Join(dir, "*.sst")); err == nil {
		for _, name := range names {
			if !live[filepath.Base(name)] {
				os.Remove(name)
			}
		}
	}
	walPath := filepath.Join(dir, "wal.log")
	if _, err := wal.Replay(walPath, func(e skiplist.Entry) {
		db.mem.Set(skiplist.Entry{Key: append([]byte(nil), e.Key...), Value: append([]byte(nil), e.Value...), Deleted: e.Deleted})
	}); err != nil {
		return nil, err
	}
	var err error
	if db.log, err = wal.Open(walPath, opt.SyncWAL); err != nil {
		return nil, err
	}
	return db, nil
}

func (db *DB) write(e skiplist.Entry) error {
	n, err := db.log.Append(e)
	if err != nil {
		return err
	}
	db.Stats.WALBytes += uint64(n)
	db.Stats.UserBytes += uint64(len(e.Key) + len(e.Value))
	db.mem.Set(e)
	if db.mem.Bytes() >= db.opt.MemtableBytes {
		return db.Flush()
	}
	return nil
}

// Put stores value under key. The slices are copied.
func (db *DB) Put(key, value []byte) error {
	return db.write(skiplist.Entry{Key: append([]byte(nil), key...), Value: append([]byte(nil), value...)})
}

// Delete removes key by writing a tombstone.
func (db *DB) Delete(key []byte) error {
	return db.write(skiplist.Entry{Key: append([]byte(nil), key...), Deleted: true})
}

// Get returns the value for key, or ErrNotFound. Newer data is checked
// first: the memtable, then level 0 from newest file to oldest, then each
// deeper level.
func (db *DB) Get(key []byte) ([]byte, error) {
	db.Stats.Gets++
	if e, ok := db.mem.Get(key); ok {
		if e.Deleted {
			return nil, ErrNotFound
		}
		return e.Value, nil
	}
	for li, level := range db.man.Levels {
		var candidates []*table
		if li == 0 || db.opt.Strategy != "leveled" {
			candidates = level // sorted newest first
		} else if i := sort.Search(len(level), func(i int) bool { return bytes.Compare(level[i].Largest, key) >= 0 }); i < len(level) {
			candidates = level[i : i+1]
		}
		for _, t := range candidates {
			if bytes.Compare(key, t.Smallest) < 0 || bytes.Compare(key, t.Largest) > 0 {
				continue
			}
			db.Stats.TablesProbed++
			e, found, err := t.r.Get(key, &db.Stats.Counters)
			if err != nil {
				return nil, err
			}
			if found {
				if e.Deleted {
					return nil, ErrNotFound
				}
				return append([]byte(nil), e.Value...), nil
			}
		}
	}
	return nil, ErrNotFound
}

func (db *DB) saveManifest() error {
	data, err := json.Marshal(&db.man)
	if err != nil {
		return err
	}
	tmp := filepath.Join(db.dir, "MANIFEST.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(db.dir, "MANIFEST")) // atomic: old or new, never half
}

func (db *DB) level(i int) []*table {
	for len(db.man.Levels) <= i {
		db.man.Levels = append(db.man.Levels, nil)
	}
	return db.man.Levels[i]
}

// Flush writes the memtable to a new level-0 table, empties the log, and
// compacts if the strategy calls for it.
func (db *DB) Flush() error {
	if db.mem.Len() == 0 {
		return nil
	}
	out, err := db.writeTables(func(emit func(skiplist.Entry) error) error {
		for _, e := range db.mem.All() {
			if err := emit(e); err != nil {
				return err
			}
		}
		return nil
	}, 1<<62)
	if err != nil {
		return err
	}
	for _, t := range out {
		db.Stats.FlushBytes += t.Size
	}
	db.Stats.Flushes++
	db.man.Levels[0] = append(out, db.level(0)...) // newest first
	if err := db.saveManifest(); err != nil {
		return err
	}
	if err := db.log.Reset(); err != nil {
		return err
	}
	db.mem = skiplist.New(int64(db.man.NextFile))
	return db.compact()
}

// writeTables streams entries from produce into one or more new tables,
// starting a new file whenever the current one reaches splitBytes.
func (db *DB) writeTables(produce func(emit func(skiplist.Entry) error) error, splitBytes uint64) ([]*table, error) {
	var out []*table
	var w *sstable.Writer
	var cur *table
	finish := func() error {
		if w == nil {
			return nil
		}
		size, err := w.Close()
		if err != nil {
			return err
		}
		cur.Size, cur.Entries, cur.Smallest, cur.Largest = size, w.Entries, w.First, w.Last()
		if cur.r, err = sstable.Open(db.path(cur.Num)); err != nil {
			return err
		}
		out = append(out, cur)
		w = nil
		return nil
	}
	err := produce(func(e skiplist.Entry) error {
		if w == nil {
			cur = &table{Num: db.man.NextFile}
			db.man.NextFile++
			var err error
			if w, err = sstable.NewWriter(db.path(cur.Num), db.opt.BlockBytes, db.opt.BloomBitsPerKey); err != nil {
				return err
			}
		}
		if err := w.Add(e); err != nil {
			return err
		}
		if w.Size() >= splitBytes {
			return finish()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, finish()
}

// merge streams the union of inputs in key order to emit. inputs[0] is the
// newest; for a key present in several, only the newest entry is kept.
// Tombstones are dropped when dropDeleted is set (nothing older can exist).
func merge(inputs []*table, dropDeleted bool, emit func(skiplist.Entry) error) error {
	its := make([]*sstable.Iterator, len(inputs))
	live := make([]bool, len(inputs))
	for i, t := range inputs {
		its[i] = t.r.Iter()
		live[i] = its[i].Next()
		if its[i].Err != nil {
			return its[i].Err
		}
	}
	for {
		best := -1
		for i := range its {
			if live[i] && (best < 0 || bytes.Compare(its[i].Entry.Key, its[best].Entry.Key) < 0) {
				best = i // ties keep the lower index, which is the newer table
			}
		}
		if best < 0 {
			return nil
		}
		e := its[best].Entry
		e = skiplist.Entry{Key: append([]byte(nil), e.Key...), Value: append([]byte(nil), e.Value...), Deleted: e.Deleted}
		for i := range its {
			for live[i] && bytes.Equal(its[i].Entry.Key, e.Key) {
				live[i] = its[i].Next()
				if its[i].Err != nil {
					return its[i].Err
				}
			}
		}
		if e.Deleted && dropDeleted {
			continue
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}

func overlaps(t *table, lo, hi []byte) bool {
	return bytes.Compare(t.Largest, lo) >= 0 && bytes.Compare(t.Smallest, hi) <= 0
}

func (db *DB) levelBytes(i int) uint64 {
	var n uint64
	for _, t := range db.level(i) {
		n += t.Size
	}
	return n
}

func (db *DB) deeperEmpty(from int) bool {
	for i := from; i < len(db.man.Levels); i++ {
		if len(db.man.Levels[i]) > 0 {
			return false
		}
	}
	return true
}

// replace installs the result of a compaction: out goes to level dst,
// the inputs disappear, the manifest is saved, then input files are deleted.
func (db *DB) replace(inputs []*table, out []*table, dst int, sorted bool) error {
	gone := map[uint64]bool{}
	for _, t := range inputs {
		gone[t.Num] = true
	}
	for i := range db.man.Levels {
		kept := db.man.Levels[i][:0:0]
		for _, t := range db.man.Levels[i] {
			if !gone[t.Num] {
				kept = append(kept, t)
			}
		}
		db.man.Levels[i] = kept
	}
	db.level(dst)
	if sorted {
		merged := append(db.man.Levels[dst], out...)
		sort.Slice(merged, func(a, b int) bool { return bytes.Compare(merged[a].Smallest, merged[b].Smallest) < 0 })
		db.man.Levels[dst] = merged
	} else {
		db.man.Levels[dst] = append(out, db.man.Levels[dst]...) // newest first
	}
	for _, t := range out {
		db.Stats.CompactBytes += t.Size
	}
	db.Stats.Compactions++
	if err := db.saveManifest(); err != nil {
		return err
	}
	for _, t := range inputs {
		t.r.Close()
		os.Remove(db.path(t.Num))
	}
	return nil
}

func (db *DB) compact() error {
	switch db.opt.Strategy {
	case "leveled":
		return db.compactLeveled()
	case "tiered":
		return db.compactTiered()
	}
	return nil
}

func (db *DB) compactTiered() error {
	for li := 0; li < len(db.man.Levels); li++ {
		if len(db.man.Levels[li]) < db.opt.Fanout {
			continue
		}
		inputs := append([]*table(nil), db.man.Levels[li]...) // newest first
		drop := db.deeperEmpty(li + 1)
		out, err := db.writeTables(func(emit func(skiplist.Entry) error) error { return merge(inputs, drop, emit) }, 1<<62)
		if err != nil {
			return err
		}
		if err := db.replace(inputs, out, li+1, false); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) compactLeveled() error {
	for {
		src := -1
		if len(db.level(0)) >= db.opt.L0Trigger {
			src = 0
		} else {
			limit := db.opt.BaseLevelBytes
			for li := 1; li < len(db.man.Levels); li++ {
				if db.levelBytes(li) > limit {
					src = li
					break
				}
				limit *= db.opt.LevelMultiplier
			}
		}
		if src < 0 {
			return nil
		}
		var inputs []*table
		if src == 0 {
			inputs = append(inputs, db.man.Levels[0]...) // all of level 0, newest first
		} else {
			// Take the first file after where this level's last compaction
			// stopped, so that work moves across the key space.
			level := db.man.Levels[src]
			i := sort.Search(len(level), func(i int) bool { return bytes.Compare(level[i].Smallest, db.cursor[src]) > 0 })
			if i == len(level) {
				i = 0
			}
			inputs = append(inputs, level[i])
			db.cursor[src] = level[i].Largest
		}
		lo, hi := inputs[0].Smallest, inputs[0].Largest
		for _, t := range inputs {
			if bytes.Compare(t.Smallest, lo) < 0 {
				lo = t.Smallest
			}
			if bytes.Compare(t.Largest, hi) > 0 {
				hi = t.Largest
			}
		}
		for _, t := range db.level(src + 1) { // older data: goes after the newer inputs
			if overlaps(t, lo, hi) {
				inputs = append(inputs, t)
			}
		}
		drop := db.deeperEmpty(src + 2)
		out, err := db.writeTables(func(emit func(skiplist.Entry) error) error { return merge(inputs, drop, emit) }, db.opt.TargetFileBytes)
		if err != nil {
			return err
		}
		if err := db.replace(inputs, out, src+1, true); err != nil {
			return err
		}
	}
}

// Shape describes the tree: files and bytes per level.
type Shape struct {
	Files []int
	Bytes []uint64
}

func (db *DB) Shape() Shape {
	var s Shape
	for i := range db.man.Levels {
		s.Files = append(s.Files, len(db.man.Levels[i]))
		s.Bytes = append(s.Bytes, db.levelBytes(i))
	}
	return s
}

// TableBytes is the total size of all table files.
func (db *DB) TableBytes() uint64 {
	var n uint64
	for i := range db.man.Levels {
		n += db.levelBytes(i)
	}
	return n
}

// Tables is the number of table files.
func (db *DB) Tables() int {
	n := 0
	for _, l := range db.man.Levels {
		n += len(l)
	}
	return n
}

// Sync forces buffered log records to disk.
func (db *DB) Sync() error { return db.log.Sync() }

// Close flushes the log and releases files. The memtable is not written
// out: it is recovered from the log on the next Open.
func (db *DB) Close() error {
	err := db.log.Close()
	for _, level := range db.man.Levels {
		for _, t := range level {
			t.r.Close()
		}
	}
	return err
}

// Check verifies the structure the read path relies on: table metadata
// matches the files, and in a leveled tree every level below 0 is one
// sorted run of non-overlapping files.
func (db *DB) Check() error {
	for li, level := range db.man.Levels {
		for i, t := range level {
			if t.r == nil || t.r.Entries != t.Entries || bytes.Compare(t.Smallest, t.Largest) > 0 {
				return fmt.Errorf("level %d table %d: bad metadata", li, t.Num)
			}
			if db.opt.Strategy == "leveled" && li > 0 && i > 0 && bytes.Compare(level[i-1].Largest, t.Smallest) >= 0 {
				return fmt.Errorf("level %d: tables %d and %d overlap", li, level[i-1].Num, t.Num)
			}
		}
	}
	return nil
}

// CompactAll merges every table into one sorted run at the deepest level
// and drops all tombstones and overwritten values. Ordinary compaction only
// reclaims deleted data when it happens to reach the level holding it; this
// forces the issue.
func (db *DB) CompactAll() error {
	if err := db.Flush(); err != nil {
		return err
	}
	var inputs []*table
	for _, level := range db.man.Levels { // shallower levels are newer
		inputs = append(inputs, level...)
	}
	if len(inputs) == 0 {
		return nil
	}
	dst, split := len(db.man.Levels)-1, uint64(1<<62)
	if db.opt.Strategy == "leveled" {
		split = db.opt.TargetFileBytes
		if dst < 1 {
			dst = 1
		}
	}
	out, err := db.writeTables(func(emit func(skiplist.Entry) error) error { return merge(inputs, true, emit) }, split)
	if err != nil {
		return err
	}
	return db.replace(inputs, out, dst, db.opt.Strategy == "leveled")
}
