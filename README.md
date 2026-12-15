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
