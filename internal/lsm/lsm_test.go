package lsm

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func small(strategy string) Options {
	o := DefaultOptions()
	o.Strategy, o.MemtableBytes, o.BlockBytes = strategy, 8<<10, 512
	o.BaseLevelBytes, o.TargetFileBytes = 32<<10, 8<<10
	return o
}

func key(i int) []byte { return []byte(fmt.Sprintf("key%07d", i)) }

func verify(t *testing.T, db *DB, model map[string]string, universe int) {
	t.Helper()
	if err := db.Check(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < universe; i++ {
		got, err := db.Get(key(i))
		want, ok := model[string(key(i))]
		if ok && (err != nil || string(got) != want) {
			t.Fatalf("%s: got %q, %v; want %q", key(i), got, err, want)
		}
		if !ok && err != ErrNotFound {
			t.Fatalf("%s: deleted or never written, but got %q, %v", key(i), got, err)
		}
	}
}

// Random puts, overwrites and deletes, checked against a map, with the
// database closed and reopened along the way.
func TestMatchesAMapThroughFlushesCompactionsAndReopens(t *testing.T) {
	for _, strategy := range []string{"leveled", "tiered", "none"} {
		t.Run(strategy, func(t *testing.T) {
			dir, opt := t.TempDir(), small(strategy)
			db, err := Open(dir, opt)
			if err != nil {
				t.Fatal(err)
			}
			rng, model, universe, compactions := rand.New(rand.NewSource(7)), map[string]string{}, 4000, 0
			for step := 0; step < 60000; step++ {
				k := key(rng.Intn(universe))
				if rng.Intn(5) == 0 {
					if err := db.Delete(k); err != nil {
						t.Fatal(err)
					}
					delete(model, string(k))
				} else {
					v := fmt.Sprintf("v%d-%s", step, bytes.Repeat([]byte("x"), rng.Intn(60)))
					if err := db.Put(k, []byte(v)); err != nil {
						t.Fatal(err)
					}
					model[string(k)] = v
				}
				if step%15000 == 14999 {
					verify(t, db, model, universe)
					compactions += db.Stats.Compactions // counters start again at every Open
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
					if db, err = Open(dir, opt); err != nil {
						t.Fatal(err)
					}
					verify(t, db, model, universe)
				}
			}
			if strategy != "none" && compactions == 0 {
				t.Fatal("no compaction ran; the test did not exercise it")
			}
			if strategy == "leveled" && len(db.Shape().Files) < 3 {
				t.Fatalf("expected at least three levels, got %v", db.Shape().Files)
			}
			db.Close()
		})
	}
}

// Deleting everything does not shrink the files: tombstones sit in the
// upper levels until a compaction carries them down to the data. A full
// compaction reclaims the space.
func TestDeletedDataLingersUntilCompactionReachesIt(t *testing.T) {
	for _, strategy := range []string{"leveled", "tiered"} {
		db, _ := Open(t.TempDir(), small(strategy))
		for i := 0; i < 5000; i++ {
			db.Put(key(i), bytes.Repeat([]byte("v"), 100))
		}
		db.Flush()
		full := db.TableBytes()
		for i := 0; i < 5000; i++ {
			db.Delete(key(i))
		}
		db.Flush()
		if _, err := db.Get(key(77)); err != ErrNotFound {
			t.Errorf("%s: deleted key came back", strategy)
		}
		lingering := db.TableBytes()
		if err := db.CompactAll(); err != nil {
			t.Fatal(err)
		}
		if lingering < full/2 || db.TableBytes() > full/50 {
			t.Errorf("%s: %d bytes with data, %d after deleting, %d after full compaction", strategy, full, lingering, db.TableBytes())
		}
		if err := db.Check(); err != nil {
			t.Error(err)
		}
		db.Put(key(5), []byte("back"))
		if v, err := db.Get(key(5)); err != nil || string(v) != "back" {
			t.Errorf("%s: write after full compaction: %q %v", strategy, v, err)
		}
		if _, err := db.Get(key(77)); err != ErrNotFound {
			t.Errorf("%s: deleted key came back after full compaction", strategy)
		}
		db.Close()
	}
}

func load(t *testing.T, strategy string, bits int) *DB {
	opt := small(strategy)
	opt.BloomBitsPerKey = bits
	db, err := Open(t.TempDir(), opt)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 40000; i++ {
		db.Put(key(rng.Intn(20000)*2), bytes.Repeat([]byte("v"), 40))
	}
	db.Flush()
	return db
}

func TestTieredWritesLessAndLeveledReadsLess(t *testing.T) {
	lev, tier := load(t, "leveled", 0), load(t, "tiered", 0)
	defer lev.Close()
	defer tier.Close()
	if lev.Stats.WriteAmplification() <= tier.Stats.WriteAmplification() {
		t.Errorf("write amplification: leveled %.2f, tiered %.2f", lev.Stats.WriteAmplification(), tier.Stats.WriteAmplification())
	}
	for _, db := range []*DB{lev, tier} {
		for i := 0; i < 5000; i++ {
			db.Get(key(i*2 + 1)) // absent keys, no filter: every candidate table costs a block read
		}
	}
	if lev.Stats.BlockReads >= tier.Stats.BlockReads {
		t.Errorf("block reads for absent keys: leveled %d, tiered %d", lev.Stats.BlockReads, tier.Stats.BlockReads)
	}
}

func TestBloomFiltersRemoveMostReadsForAbsentKeys(t *testing.T) {
	without, with := load(t, "tiered", 0), load(t, "tiered", 10)
	defer without.Close()
	defer with.Close()
	for _, db := range []*DB{without, with} {
		for i := 0; i < 5000; i++ {
			if _, err := db.Get(key(i*2 + 1)); err != ErrNotFound {
				t.Fatal("absent key found")
			}
		}
	}
	if with.Stats.BlockReads*10 > without.Stats.BlockReads {
		t.Errorf("block reads: %d with filters, %d without", with.Stats.BlockReads, without.Stats.BlockReads)
	}
	if with.Stats.FilterNegatives == 0 || with.Stats.FilterFalsePositives != with.Stats.BlockReads {
		t.Errorf("counters: %+v", with.Stats.Counters)
	}
}

func TestEmptyDatabaseAndEmptyValues(t *testing.T) {
	dir := t.TempDir()
	db, _ := Open(dir, small("leveled"))
	if _, err := db.Get([]byte("x")); err != ErrNotFound {
		t.Fatal(err)
	}
	db.Put([]byte("empty"), nil)
	db.Flush()
	db.Close()
	db, _ = Open(dir, small("leveled"))
	defer db.Close()
	if v, err := db.Get([]byte("empty")); err != nil || len(v) != 0 {
		t.Fatalf("%q %v", v, err)
	}
}
