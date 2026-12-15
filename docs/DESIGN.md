# Design

## Why log-structured

A B-tree updates data where it lives, which on disk means random writes. An LSM-tree never updates anything: it appends to a log, keeps recent data sorted in memory, and writes sorted files in one sequential pass. Reads then have to look in several places, and compaction is the continuing cost of keeping that number small.

## Newest first

The same key can exist in the memtable and in any number of tables. Correctness rests on one rule: consult sources from newest to oldest and stop at the first that has the key. The engine maintains the order as follows.

- Level 0 is a list with the newest file first.
- Leveled: levels 1 and deeper hold strictly older data than the levels above, and within a level no two files share a key, so order within the level is irrelevant.
- Tiered: a level's files are merged all at once into the next level, so every file in level i+1 is older than every file in level i; within a level the newest is first.

A merge gives its inputs the same order and, for equal keys, keeps only the entry from the newest input.

## When tombstones may be dropped

A tombstone must survive as long as an older value for its key could exist below it. A compaction drops tombstones only when every level deeper than its output is empty. The output level itself is safe because every file there that overlaps the merge is one of its inputs.

## Crash safety

The order of operations after a flush or compaction is: write the new table files and sync them; write the new manifest and rename it into place; only then delete the input files and empty the log. A crash at any point leaves either the old manifest (new files are orphans, removed on open; the log still holds the memtable) or the new one (old files may remain as orphans). Replaying a log whose contents were already flushed is harmless: it puts the same entries back in the memtable, where they shadow identical ones on disk.

## Leveled compaction details

- Level 0 is compacted whole, because its files overlap each other.
- For deeper levels one file is chosen, the first one after where the previous compaction of that level stopped, so that work rotates through the key space instead of repeatedly rewriting the same range.
- Output is cut into files of about 2 MB so that later compactions can pick a small piece.

## What is in memory

Per open table: its index (one key per 4 KB block) and its Bloom filter. For the 46 MB experiment that is about 0.3 MB of filters and less of index. Data blocks are not cached by the engine.
