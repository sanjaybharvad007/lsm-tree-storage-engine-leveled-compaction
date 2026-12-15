# File formats

All integers are little-endian. A *uvarint* is Go's variable-length unsigned integer.

## Directory

| File | Purpose |
|---|---|
| `MANIFEST` | JSON: next file number and the tables in each level. Replaced atomically by writing `MANIFEST.tmp` and renaming. |
| `wal.log` | Write-ahead log of everything in the memtable. Emptied after each flush. |
| `000001.sst`, ... | Sorted tables. A file not listed in the manifest is garbage and is removed on open. |

## Log record

```
length   uint32     bytes in the payload
crc      uint32     CRC-32 (IEEE) of the payload
payload  flag       1 byte: 0 put, 1 delete
         key length uvarint
         key
         value      the rest of the payload
```

Replay stops at the first record that is incomplete or fails its checksum.

## Sorted table

```
data block 0     entries, about 4 KB
crc              uint32, CRC-32 of the block
data block 1
crc
...
index            for each block: key length (uvarint), last key, offset (uvarint), size (uvarint)
filter           Bloom filter bits, then 1 byte: number of probes. Absent if filters are off.
footer           48 bytes: index offset, index length, filter offset, filter length,
                 entry count, magic number 0x4c534d5461626c65 (each uint64)
```

Entry inside a data block:

```
flag          1 byte: 0 put, 1 delete
key length    uvarint
value length  uvarint
key
value
```

Keys within a table are unique and strictly increasing. A lookup binary-searches the index for the first block whose last key is not below the target, reads that one block, verifies its checksum and scans it.

## Bloom filter

`m` bits for `n` keys at `b` bits per key (`m = n × b`, rounded up to a byte), with `k = round(b × ln 2)` probes. The two hash values come from the halves of one 64-bit FNV-1a hash; probe `i` is `h1 + i × h2` modulo `m`, with `h2` forced odd.
