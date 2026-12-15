// Package wal is the write-ahead log: every change is appended here before
// it is applied in memory, so a crash loses nothing that was written.
//
// Record: length (4 bytes), CRC-32 of the payload (4 bytes), payload.
// Payload: flag (0 put, 1 delete), key length (uvarint), key, value.
package wal

import (
	"bufio"
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/skiplist"
)

type Log struct {
	f    *os.File
	w    *bufio.Writer
	sync bool
}

// Open opens the log for appending, creating it if needed. With sync, every
// append is forced to disk before it returns.
func Open(path string, sync bool) (*Log, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &Log{f: f, w: bufio.NewWriterSize(f, 64<<10), sync: sync}, nil
}

// Append writes one record and returns the bytes added to the log.
func (l *Log) Append(e skiplist.Entry) (int, error) {
	payload := make([]byte, 0, 1+binary.MaxVarintLen32+len(e.Key)+len(e.Value))
	if e.Deleted {
		payload = append(payload, 1)
	} else {
		payload = append(payload, 0)
	}
	payload = binary.AppendUvarint(payload, uint64(len(e.Key)))
	payload = append(payload, e.Key...)
	payload = append(payload, e.Value...)
	var head [8]byte
	binary.LittleEndian.PutUint32(head[:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(head[4:], crc32.ChecksumIEEE(payload))
	if _, err := l.w.Write(head[:]); err != nil {
		return 0, err
	}
	if _, err := l.w.Write(payload); err != nil {
		return 0, err
	}
	if l.sync {
		if err := l.Sync(); err != nil {
			return 0, err
		}
	}
	return 8 + len(payload), nil
}

// Flush hands buffered records to the operating system.
func (l *Log) Flush() error { return l.w.Flush() }

// Sync flushes and forces the log to disk.
func (l *Log) Sync() error {
	if err := l.w.Flush(); err != nil {
		return err
	}
	return l.f.Sync()
}

// Reset empties the log, after its contents are safely in a table.
func (l *Log) Reset() error {
	if err := l.w.Flush(); err != nil {
		return err
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	_, err := l.f.Seek(0, io.SeekStart)
	return err
}

func (l *Log) Close() error {
	if err := l.w.Flush(); err != nil {
		return err
	}
	return l.f.Close()
}

// Replay calls fn for every intact record in order. A torn or corrupt
// record ends the replay: it and everything after it were never
// acknowledged as durable. Returns the number of records replayed.
func Replay(path string, fn func(skiplist.Entry)) (int, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	n := 0
	for {
		var head [8]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return n, nil
		}
		size := binary.LittleEndian.Uint32(head[:4])
		if size == 0 || size > 1<<30 {
			return n, nil
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			return n, nil
		}
		if crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(head[4:]) {
			return n, nil
		}
		klen, used := binary.Uvarint(payload[1:])
		if used <= 0 || 1+used+int(klen) > len(payload) {
			return n, nil
		}
		key := payload[1+used : 1+used+int(klen)]
		fn(skiplist.Entry{Key: key, Value: payload[1+used+int(klen):], Deleted: payload[0] == 1})
		n++
	}
}
