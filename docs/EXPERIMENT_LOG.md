# Experiment log

## 1. Components

Filter, memtable, log and table format were each written with their tests and passed first time. The engine compiled and the table tests passed.

## 2. First engine test run: two failures

- "No compaction ran": the test read the compaction counter from a database it had just reopened. Counters are per open. The test now sums across opens.
- "Deleted data is reclaimed": 508,304 bytes on disk (leveled) and 574,813 (tiered) after deleting all 5,000 keys of a 595,050-byte database and writing 20,000 small unrelated records. Not a bug in the engine. The tombstones were in the upper levels; the data was two levels down; the levels between were below their limits, so no compaction joined them. Added `CompactAll` and changed the test to state what actually happens: space lingers, then a full compaction removes it.

## 3. Benchmarks

400,000 writes, 100-byte values.

- Write amplification 1.02 / 2.71 / 4.61 for none / tiered / leveled.
- Absent-key block reads without filters: 52.0 / 4.00 / 1.70. With 10-bit filters: 0.42 / 0.03 / 0.01.
- Filter false positive rates within a few percent of theory from 2 to 20 bits.
- Level size ratio 4, 10, 25: identical results (4.51, same tree). The second level never reaches its limit at this data size.
- Tiered fan-in 2, 4, 8: write amplification 4.87, 2.68, 1.84; files 3, 4, 10.

## 4. An apparent anomaly

Lookups of "present" keys read 0.87 blocks on average with filters. 173,000 of the 200,000 keys in the range were ever written; the other 14% of lookups are for absent keys and cost nothing.

## Not done

- Background compaction, concurrent access, write stalls.
- Range scans, snapshots, batches.
- Block cache, compression, prefix compression of keys.
- Compaction triggered by tombstone density.
- A data set larger than memory, with timings that mean something.
- Killing the process at random points; fault injection inside compaction.
- Skewed and sequential workloads.
