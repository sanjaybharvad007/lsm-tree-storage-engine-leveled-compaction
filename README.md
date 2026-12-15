# LSM-Tree Storage Engine with Leveled and Tiered Compaction

**A log-structured merge-tree storage engine written from scratch in Go: the design behind Google's Bigtable and LevelDB, and through them RocksDB and Cassandra. Write-ahead log, skiplist memtable, immutable sorted tables with Bloom filters and checksums, two compaction strategies, crash recovery. Tested against an in-memory model and measured for the three costs every such engine trades against each other.**

![Compaction strategies](results/figures/fig1_strategies.png)

No dependencies beyond the Go standard library. About 2,000 lines including tests.

| Question | Measured answer |
|---|---|
| What does compaction cost in writes? | Leveled writes every byte to disk 4.6 times; tiered 2.7 times; no compaction 1.0. |
| What does it buy in reads? | A lookup considers 1.7 files with leveled, 4 with tiered, 52 with none. |
| And in space? | 1.19 bytes on disk per live byte with leveled, 1.83 with tiered, 2.37 with none. |
| What do Bloom filters do? | At 10 bits per key, lookups of absent keys read 0.03 blocks instead of 4.0, for 1% more disk. |
| Do the filters behave as theory says? | Measured false positive rate 0.83% at 10 bits; theory 0.82%. |
| Does it survive a crash? | Synced writes are recovered with the log's torn tail discarded; 300,000 records replay in 142 ms. |

---

## Contents

1. [Summary of findings](#1-summary-of-findings)
2. [How it works](#2-how-it-works)
3. [Setup](#3-setup)
4. [Results](#4-results)
5. [What did not work](#5-what-did-not-work)
6. [Limitations](#6-limitations)
7. [Reproducing](#7-reproducing)
8. [Repository layout](#8-repository-layout)
9. [Testing](#9-testing)
10. [References](#10-references)

---

## 1. Summary of findings

| # | Finding | Section |
|---|---|---|
| 1 | **Write, read and space cost cannot all be low.** Going from no compaction to tiered to leveled, write amplification rises 1.0 → 2.7 → 4.6 while files per lookup fall 52 → 4 → 1.7 and space overhead falls 2.37 → 1.83 → 1.19. | §4.1 |
| 2 | **Bloom filters change which strategy is affordable.** Without filters, an absent-key lookup reads 4.0 blocks under tiered and 1.7 under leveled. With 10-bit filters it reads 0.03 and 0.01: the read penalty of the cheaper-to-write strategy nearly disappears. | §4.1, §4.2 |
| 3 | **Filters match theory within a few percent** from 2 to 20 bits per key, and cost 0.1% of disk space per bit. | §4.2 |
| 4 | **Filters do nothing for keys that exist.** A present key costs about one block read however large the filter. | §4.2 |
| 5 | **Write amplification grows with the logarithm of the data.** From 3 MB to 91 MB written, leveled goes from 0.9 to 7.0 and tiered from 0.9 to 3.4. | §4.3 |
| 6 | **Deleting data does not free space.** After deleting every key, the files were still more than half their original size; a tombstone only removes data when compaction carries it down to the level where the data lives. A full compaction reclaimed 98%. | §5 |
| 7 | **Forcing every write to disk costs 35×**: 521,000 writes per second with a buffered log, 14,900 with a sync per write. | §4.5 |

---

## 2. How it works

```
Put(key, value)
   |
   v
write-ahead log  ->  memtable (skiplist, in memory)
                         | full
                         v
                    level 0: sorted table files, newest first, may overlap
                         | compaction
                         v
                    level 1, 2, ...: larger, older
```

**Write path.** A write is appended to the log, then inserted into the memtable. Nothing else. When the memtable reaches 1 MB it is written out as a sorted table file, the manifest is updated, and the log is emptied.

**Sorted tables** (`internal/sstable`) are immutable. Entries are packed into 4 KB blocks, each with a CRC-32. An index of each block's last key and a Bloom filter over all keys are loaded into memory when the table is opened, so a lookup costs at most one block read per table, and usually none if the key is not there. Format: [`docs/FORMAT.md`](docs/FORMAT.md).

**Read path.** Newest data first: memtable, then level 0 from newest file to oldest, then deeper levels. The first table that has the key answers; a tombstone means "deleted".

**Compaction** (`internal/lsm`) merges tables so reads do not have to check dozens of files.

| Strategy | Rule | Character |
|---|---|---|
| leveled | Level 0 is merged into level 1 when it has 4 files. Each deeper level is one sorted run of non-overlapping 2 MB files and may be 10 times larger than the one above; when a level is over its limit, one file is merged into the overlapping files below. | Few files per lookup, little wasted space, data rewritten often |
| tiered | When a level has 4 files, merge them into one file on the next level. | Data rewritten once per level, more files per lookup, more stale data |
| none | Never merge. | Baseline |

**Recovery.** The manifest (a small JSON file, replaced atomically by rename) lists the live tables. On open: load it, delete table files it does not mention (left by an interrupted compaction), replay the log into a fresh memtable. A record with a bad checksum or cut short ends the replay.

---

## 3. Setup

- **Workload**: 400,000 writes of 100-byte random values to keys drawn at random from 200,000 (so most keys are overwritten; 173,000 distinct keys end up stored; 46 MB of keys and values written).
- **Lookups**: 50,000 keys drawn from the written range (86% of which exist) and 50,000 keys guaranteed absent.
- **Defaults**: 1 MB memtable, 4 KB blocks, 10 filter bits per key.
- **What is measured**: counters first (bytes written, blocks read, files considered), because they do not depend on the machine. Times are given too, but every block read here is served from the operating system's page cache, so they say little about a database larger than memory.
- **Machine**: 2 cores of an Intel Xeon at 2.3 GHz, Go 1.24, a cloud virtual disk.

Write amplification is table bytes written (flushes plus compactions) divided by key and value bytes the user wrote. Space amplification is table bytes on disk divided by the bytes of the distinct live keys and values.

---

## 4. Results

Full tables: [`results/tables.md`](results/tables.md).

### 4.1 Compaction strategies

The figure at the top.

| | No compaction | Tiered | Leveled |
|---|---:|---:|---:|
| Write amplification | 1.02 | 2.71 | 4.61 |
| Table files | 52 | 4 | 13 |
| Disk space, MB | 46.7 | 36.1 | 23.5 |
| Space amplification | 2.37 | 1.83 | 1.19 |
| Writes per second | 609,000 | 383,000 | 300,000 |
| **Absent key**: files considered | 52 | 4.0 | 1.7 |
| Blocks read, no filters | 52.0 | 4.00 | 1.70 |
| Blocks read, 10-bit filters | 0.42 | 0.03 | 0.01 |
| **Key from the written range**: blocks read, no filters | 23.0 | 2.58 | 1.45 |
| Blocks read, 10-bit filters | 1.05 | 0.88 | 0.87 |

- **Without compaction** the database is 52 overlapping files holding every version ever written. Writing is as cheap as it can be and everything else is bad.
- **Leveled** keeps the tree tight: a lookup below level 0 touches exactly one file per level, and old versions are merged away quickly, so only 16% of the disk is stale data.
- **Tiered** writes 41% less than leveled and pays with 2.4 times the files per lookup and 54% more disk.
- **Filters hide most of the read difference.** That is why write-heavy systems can afford tiered compaction.

### 4.2 Bloom filters

![Bloom filters](results/figures/fig2_bloom.png)

Tiered tree of 4 files; lookups of absent keys:

| Bits per key | False positive rate, measured | Theory | Blocks read per lookup | Extra disk |
|---:|---:|---:|---:|---:|
| 0 | | | 4.00 | |
| 2 | 39.7% | 39.3% | 1.59 | 0.2% |
| 6 | 5.70% | 5.61% | 0.23 | 0.6% |
| 10 | 0.83% | 0.82% | 0.03 | 1.1% |
| 15 | 0.061% | 0.074% | 0.002 | 1.6% |
| 20 | 0.008% | 0.007% | 0.0003 | 2.1% |

The measured rate tracks the formula across four orders of magnitude. Ten bits per key removes 99% of wasted reads for 1% of disk; going to twenty buys little more.

For keys that exist the picture is different: blocks read fall from 2.58 without filters to 0.88 and stay there. The filter spares the files that do not hold the key; the one that does must still be read.

### 4.3 Growth

![Growth](results/figures/fig3_scaling.png)

| Megabytes written | Leveled: write amplification | Files per level | Tiered: write amplification | Files per level |
|---:|---:|---|---:|---|
| 2.9 | 0.88 | 3 | 0.88 | 3 |
| 11 | 2.42 | 1, 4 | 1.85 | 1, 3 |
| 46 | 5.31 | 1, 4, 13 | 2.86 | 1, 1, 3 |
| 91 | 6.99 | 1, 4, 29 | 3.42 | 1, 2, 2, 1 |

Every time the data outgrows the deepest level a new one appears and every byte gains another round of rewriting. Leveled pays more per level because a file merged into a level ten times larger drags the overlapping part of that level along with it.

(The first row is below 1.0 because a key overwritten while still in the memtable is written to disk only once.)

### 4.4 Tuning

Tiered, by how many files are merged at once (no filters, to expose the read cost):

| Files merged at once | Write amplification | Files | Blocks read, absent key |
|---:|---:|---:|---:|
| 2 | 4.87 | 3 | 3.0 |
| 4 | 2.68 | 4 | 4.0 |
| 8 | 1.84 | 10 | 10.0 |

One knob slides the engine along the same trade: merge rarely and write less, read more.

### 4.5 Durability

| | |
|---|---:|
| Writes per second, log buffered | 521,000 |
| Writes per second, log forced to disk on every write | 14,900 |
| Recovery of 300,000 records (37 MB of log) | 142 ms |

The 35× gap is why databases offer group commit and why "durable" always needs the question "after how long?". The sync figure is high for a real disk; this virtual disk may not truly flush on request, so take it as a lower bound on the cost.

---

## 5. What did not work

- **I expected deleting everything to shrink the database.** The test asserting that failed: 508 KB on disk after deleting all 595 KB of data and continuing to write elsewhere. A delete writes a tombstone at the top of the tree. The data it shadows sits levels below and is only removed when a compaction brings the two together, and nothing forces that: the levels in between were under their size limits. I added `CompactAll`, which merges everything and drops tombstones; after it the same database was under 2% of its original size. Production engines trigger compaction on tombstone density for this reason. This engine does not.
- **The size ratio between levels was meant to be the leveled tuning knob.** Ratios of 4, 10 and 25 produced identical trees: with 46 MB of data and an 8 MB first level, the second level never fills at any of those ratios. The experiment is in the tables file; it shows nothing.
- **A test claimed no compaction had run** when hundreds had. Counters restart at every open, and the test reopened the database just before checking.
- **"Present key" lookups read fewer than one block on average**, which looked like a bug. Keys are drawn at random from a range of which 14% was never written, so 14% of those lookups are for absent keys and are stopped by the filters.

---

## 6. Limitations

- **Single-threaded and synchronous.** No concurrent readers or writers, and compaction runs inside the write that triggered it, so a write occasionally waits for a merge. Real engines compact in background threads and throttle writers; the stalls that causes are a major topic this project does not touch.
- **No range scans or iterators** in the public interface, no snapshots, no transactions, no batch writes.
- **No block cache and no compression.** Every block read goes to the operating system. Here that is the page cache, which is why times are microseconds.
- **Data smaller than memory.** The largest experiment writes 91 MB. Behaviour on a disk-bound database (the case these engines exist for) is inferred from block counts, not timed.
- **Tombstones are reclaimed only when ordinary compaction reaches them** or by a manual full compaction (§5).
- **The manifest is rewritten whole** on every change, and directory entries are not synced after rename. A real engine appends to a manifest log and syncs the directory.
- **Crash testing is by simulation**: tests reopen the directory without closing and tear the end off the log. The process was never actually killed mid-write, and no fault was injected during compaction other than leaving an orphan file.
- **One workload**: uniform random keys, fixed-size values. Skewed and sequential workloads behave differently.
- **Single runs**; counters are deterministic, times are not.

---

## 7. Reproducing

Requirements: Go 1.22 or later. Python with matplotlib only to redraw figures.

```bash
go test ./...                       # 20 tests, about 8 seconds
go run ./cmd/lsm-bench              # all experiments, about 100 seconds; writes to a temporary directory
python3 scripts/report.py

go run ./cmd/lsm-cli -dir ./data put name Ada
go run ./cmd/lsm-cli -dir ./data get name
go run ./cmd/lsm-cli -dir ./data stats
```

Byte and block counts reproduce exactly (the workload is seeded). Times depend on the machine.

---

## 8. Repository layout

```
internal/
  bloom/       Bloom filter
  skiplist/    the memtable
  wal/         write-ahead log with checksums and torn-tail handling
  sstable/     immutable sorted table: writer, reader, iterator
  lsm/         the engine: write path, read path, flush, compaction, manifest, recovery
cmd/
  lsm-bench/   the experiments
  lsm-cli/     put, get, del, stats, compact from the command line
scripts/
  report.py    figures and tables
results/       measurements, tables, figures
docs/
  FORMAT.md          file formats
  DESIGN.md          decisions and their reasons
  EXPERIMENT_LOG.md  what was tried, in order
```

---

## 9. Testing

- **Model test.** 60,000 random puts, overwrites and deletes per strategy, checked key by key against a Go map, with the database closed and reopened four times and a tiny memtable so that hundreds of flushes and compactions happen. Structure is checked each time (leveled levels are sorted and non-overlapping; metadata matches files).
- **Crash recovery.** Reopen without closing, with the unsynced end of the log cut off: every synced write is there, the torn one is not.
- **Orphans.** A table file the manifest does not list is deleted on open.
- **Deletes.** Deleted keys stay deleted through flushes and full compaction; space is reclaimed by full compaction.
- **Trade-offs.** Tiered writes less than leveled; leveled reads fewer blocks; filters cut absent-key reads by more than 10×.
- **Tables.** Every key found, absent keys not found, iteration in order, out-of-order writes rejected, a flipped byte and a truncated file detected.
- **Log.** Round trip; torn tail at three cut points; corruption mid-file stops replay; reset.
- **Filter.** No false negatives; false positive rate near theory.
- **Memtable.** Agrees with a map; stays sorted; size accounting.

---

## 10. References

- O'Neil, Cheng, Gawlick, O'Neil. *The Log-Structured Merge-Tree (LSM-Tree).* Acta Informatica, 1996.
- Chang, Dean, Ghemawat, et al. *Bigtable: A Distributed Storage System for Structured Data.* OSDI 2006.
- Ghemawat, Dean. *LevelDB.* github.com/google/leveldb. (Implementation notes on the table format and leveled compaction.)
- Bloom. *Space/Time Trade-offs in Hash Coding with Allowable Errors.* Communications of the ACM, 1970.
- Pugh. *Skip Lists: A Probabilistic Alternative to Balanced Trees.* Communications of the ACM, 1990.
- Dayan, Athanassoulis, Idreos. *Monkey: Optimal Navigable Key-Value Store.* SIGMOD 2017.
- Luo, Carey. *LSM-based Storage Techniques: A Survey.* VLDB Journal, 2020.

## Licence

MIT. See [LICENSE](LICENSE).
