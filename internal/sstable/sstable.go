// Package sstable is the on-disk sorted table: immutable, written once.
//
//	data blocks   entries in key order, about BlockBytes each, then a CRC-32
//	index         last key, offset and size of every block
//	filter        Bloom filter over all keys (may be empty)
//	footer        positions of index and filter, entry count, magic number
//
// An entry is: flag (0 put, 1 delete), key length, value length (uvarints),
// key, value.
package sstable

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"sort"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/bloom"
	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/skiplist"
)

const (
	magic      = 0x4c534d5461626c65 // "LSMTable"
	footerSize = 48
)

var ErrCorrupt = errors.New("sstable: corrupt")

// Writer builds a table from entries added in strictly increasing key order.
type Writer struct {
	f          *os.File
	w          *bufio.Writer
	blockBytes int
	bitsPerKey int
	block      []byte
	index      []byte
	keys       [][]byte
	last       []byte
	offset     uint64
	Entries    int
	First      []byte
}

func NewWriter(path string, blockBytes, bitsPerKey int) (*Writer, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &Writer{f: f, w: bufio.NewWriterSize(f, 256<<10), blockBytes: blockBytes, bitsPerKey: bitsPerKey}, nil
}

func (w *Writer) Add(e skiplist.Entry) error {
	if w.Entries > 0 && bytes.Compare(e.Key, w.last) <= 0 {
		return errors.New("sstable: keys must be added in increasing order")
	}
	flag := byte(0)
	if e.Deleted {
		flag = 1
	}
	w.block = append(w.block, flag)
	w.block = binary.AppendUvarint(w.block, uint64(len(e.Key)))
	w.block = binary.AppendUvarint(w.block, uint64(len(e.Value)))
	w.block = append(w.block, e.Key...)
	w.block = append(w.block, e.Value...)
	w.last = append(w.last[:0], e.Key...)
	if w.Entries == 0 {
		w.First = append([]byte(nil), e.Key...)
	}
	if w.bitsPerKey > 0 {
		w.keys = append(w.keys, append([]byte(nil), e.Key...))
	}
	w.Entries++
	if len(w.block) >= w.blockBytes {
		return w.finishBlock()
	}
	return nil
}

func (w *Writer) finishBlock() error {
	if len(w.block) == 0 {
		return nil
	}
	var crc [4]byte
	binary.LittleEndian.PutUint32(crc[:], crc32.ChecksumIEEE(w.block))
	if _, err := w.w.Write(w.block); err != nil {
		return err
	}
	if _, err := w.w.Write(crc[:]); err != nil {
		return err
	}
	w.index = binary.AppendUvarint(w.index, uint64(len(w.last)))
	w.index = append(w.index, w.last...)
	w.index = binary.AppendUvarint(w.index, w.offset)
	w.index = binary.AppendUvarint(w.index, uint64(len(w.block)))
	w.offset += uint64(len(w.block)) + 4
	w.block = w.block[:0]
	return nil
}

// Size is the number of bytes written to data blocks so far.
func (w *Writer) Size() uint64 { return w.offset + uint64(len(w.block)) }

// Last is the largest key added.
func (w *Writer) Last() []byte { return append([]byte(nil), w.last...) }

// Close writes index, filter and footer, forces the file to disk and
// returns its total size.
func (w *Writer) Close() (uint64, error) {
	if err := w.finishBlock(); err != nil {
		return 0, err
	}
	var filter []byte
	if w.bitsPerKey > 0 {
		filter = bloom.New(w.keys, w.bitsPerKey)
	}
	var foot [footerSize]byte
	binary.LittleEndian.PutUint64(foot[0:], w.offset)
	binary.LittleEndian.PutUint64(foot[8:], uint64(len(w.index)))
	binary.LittleEndian.PutUint64(foot[16:], w.offset+uint64(len(w.index)))
	binary.LittleEndian.PutUint64(foot[24:], uint64(len(filter)))
	binary.LittleEndian.PutUint64(foot[32:], uint64(w.Entries))
	binary.LittleEndian.PutUint64(foot[40:], magic)
	for _, part := range [][]byte{w.index, filter, foot[:]} {
		if _, err := w.w.Write(part); err != nil {
			return 0, err
		}
	}
	if err := w.w.Flush(); err != nil {
		return 0, err
	}
	if err := w.f.Sync(); err != nil {
		return 0, err
	}
	return w.offset + uint64(len(w.index)+len(filter)+footerSize), w.f.Close()
}

type blockRef struct {
	last         []byte
	offset, size uint64
}

// Reader serves lookups from one table. Index and filter are held in
// memory; data blocks are read from the file on demand.
type Reader struct {
	f       *os.File
	blocks  []blockRef
	filter  bloom.Filter
	Entries int
}

// Lookup counters, added to by Get.
type Counters struct {
	BlockReads, FilterNegatives, FilterFalsePositives int64
}

func Open(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Size() < footerSize {
		f.Close()
		return nil, ErrCorrupt
	}
	var foot [footerSize]byte
	if _, err := f.ReadAt(foot[:], info.Size()-footerSize); err != nil || binary.LittleEndian.Uint64(foot[40:]) != magic {
		f.Close()
		return nil, ErrCorrupt
	}
	iOff, iLen := binary.LittleEndian.Uint64(foot[0:]), binary.LittleEndian.Uint64(foot[8:])
	fOff, fLen := binary.LittleEndian.Uint64(foot[16:]), binary.LittleEndian.Uint64(foot[24:])
	if iOff+iLen+fLen+footerSize != uint64(info.Size()) || fOff != iOff+iLen {
		f.Close()
		return nil, ErrCorrupt
	}
	meta := make([]byte, iLen+fLen)
	if _, err := f.ReadAt(meta, int64(iOff)); err != nil {
		f.Close()
		return nil, err
	}
	r := &Reader{f: f, Entries: int(binary.LittleEndian.Uint64(foot[32:]))}
	if fLen > 0 {
		r.filter = bloom.Filter(meta[iLen:])
	}
	for idx := meta[:iLen]; len(idx) > 0; {
		klen, n := binary.Uvarint(idx)
		if n <= 0 || uint64(len(idx)) < uint64(n)+klen {
			f.Close()
			return nil, ErrCorrupt
		}
		key := idx[n : n+int(klen)]
		idx = idx[n+int(klen):]
		off, n1 := binary.Uvarint(idx)
		size, n2 := binary.Uvarint(idx[max(n1, 0):])
		if n1 <= 0 || n2 <= 0 {
			f.Close()
			return nil, ErrCorrupt
		}
		idx = idx[n1+n2:]
		r.blocks = append(r.blocks, blockRef{key, off, size})
	}
	return r, nil
}

func (r *Reader) Close() error { return r.f.Close() }

func (r *Reader) readBlock(b blockRef) ([]byte, error) {
	buf := make([]byte, b.size+4)
	if _, err := r.f.ReadAt(buf, int64(b.offset)); err != nil {
		return nil, err
	}
	if crc32.ChecksumIEEE(buf[:b.size]) != binary.LittleEndian.Uint32(buf[b.size:]) {
		return nil, ErrCorrupt
	}
	return buf[:b.size], nil
}

func next(block []byte) (skiplist.Entry, []byte, error) {
	if len(block) < 3 {
		return skiplist.Entry{}, nil, ErrCorrupt
	}
	klen, n1 := binary.Uvarint(block[1:])
	if n1 <= 0 {
		return skiplist.Entry{}, nil, ErrCorrupt
	}
	vlen, n2 := binary.Uvarint(block[1+n1:])
	start := 1 + n1 + n2
	if n2 <= 0 || uint64(len(block)) < uint64(start)+klen+vlen {
		return skiplist.Entry{}, nil, ErrCorrupt
	}
	end := start + int(klen) + int(vlen)
	return skiplist.Entry{Key: block[start : start+int(klen)], Value: block[start+int(klen) : end], Deleted: block[0] == 1}, block[end:], nil
}

// Get looks a key up. found is false if the table does not hold the key;
// a found entry may be a tombstone.
func (r *Reader) Get(key []byte, c *Counters) (e skiplist.Entry, found bool, err error) {
	if r.filter != nil && !r.filter.MayContain(key) {
		c.FilterNegatives++
		return e, false, nil
	}
	i := sort.Search(len(r.blocks), func(i int) bool { return bytes.Compare(r.blocks[i].last, key) >= 0 })
	if i < len(r.blocks) {
		block, err := r.readBlock(r.blocks[i])
		if err != nil {
			return e, false, err
		}
		c.BlockReads++
		for len(block) > 0 {
			var cur skiplist.Entry
			if cur, block, err = next(block); err != nil {
				return e, false, err
			}
			if cmp := bytes.Compare(cur.Key, key); cmp == 0 {
				return cur, true, nil
			} else if cmp > 0 {
				break
			}
		}
	}
	if r.filter != nil {
		c.FilterFalsePositives++
	}
	return e, false, nil
}

// Iterator walks a table in key order.
type Iterator struct {
	r     *Reader
	i     int
	block []byte
	Entry skiplist.Entry
	Err   error
}

func (r *Reader) Iter() *Iterator { return &Iterator{r: r} }

// Next advances to the next entry and reports whether there is one.
func (it *Iterator) Next() bool {
	for len(it.block) == 0 {
		if it.i >= len(it.r.blocks) {
			return false
		}
		it.block, it.Err = it.r.readBlock(it.r.blocks[it.i])
		it.i++
		if it.Err != nil {
			return false
		}
	}
	it.Entry, it.block, it.Err = next(it.block)
	return it.Err == nil
}
