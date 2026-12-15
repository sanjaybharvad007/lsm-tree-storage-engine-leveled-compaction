// Command lsm-bench runs the experiments and writes results/results.json.
//
//	go run ./cmd/lsm-bench [-out results/results.json] [-only strategies,bloom] [-n 400000]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/bloom"
	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/lsm"
)

const valueBytes = 100

func key(i int) []byte { return []byte(fmt.Sprintf("user%010d", i)) }

type loaded struct {
	db       *lsm.DB
	dir      string
	seconds  float64
	distinct int
}

// load writes n values to random keys drawn from [0, universe), using even
// numbers only so that odd numbers are guaranteed absent.
func load(opt lsm.Options, n, universe int, seed int64) loaded {
	dir, err := os.MkdirTemp("", "lsm-bench-")
	check(err)
	db, err := lsm.Open(dir, opt)
	check(err)
	rng := rand.New(rand.NewSource(seed))
	value := make([]byte, valueBytes)
	seen := make(map[int]struct{}, universe)
	start := time.Now()
	for i := 0; i < n; i++ {
		k := rng.Intn(universe)
		seen[k] = struct{}{}
		rng.Read(value)
		check(db.Put(key(2*k), value))
	}
	check(db.Flush())
	return loaded{db, dir, time.Since(start).Seconds(), len(seen)}
}

func (l loaded) close() {
	l.db.Close()
	os.RemoveAll(l.dir)
}

type readCost struct {
	MicrosPerGet   float64 `json:"micros_per_get"`
	BlockReads     float64 `json:"block_reads_per_get"`
	TablesProbed   float64 `json:"tables_probed_per_get"`
	FalsePositives float64 `json:"filter_false_positive_rate"`
}

// reads looks up n keys, present or absent, and reports the cost per lookup.
// Time is the median of three passes; counters come from the first.
func reads(db *lsm.DB, n, universe int, present bool) readCost {
	var times []float64
	var out readCost
	for pass := 0; pass < 3; pass++ {
		rng := rand.New(rand.NewSource(99))
		before := db.Stats
		start := time.Now()
		for i := 0; i < n; i++ {
			k := 2 * rng.Intn(universe)
			if !present {
				k++
			}
			db.Get(key(k))
		}
		times = append(times, 1e6*time.Since(start).Seconds()/float64(n))
		if pass == 0 {
			d := db.Stats
			out.BlockReads = float64(d.BlockReads-before.BlockReads) / float64(n)
			out.TablesProbed = float64(d.TablesProbed-before.TablesProbed) / float64(n)
			if neg, fp := d.FilterNegatives-before.FilterNegatives, d.FilterFalsePositives-before.FilterFalsePositives; !present && neg+fp > 0 {
				out.FalsePositives = float64(fp) / float64(neg+fp)
			}
		}
	}
	sort.Float64s(times)
	out.MicrosPerGet = times[1]
	return out
}

type row map[string]any

func describe(l loaded, n int) row {
	s := l.db.Stats
	live := float64(l.distinct * (len(key(0)) + valueBytes))
	return row{
		"writes": n, "distinct_keys": l.distinct, "user_mb": float64(s.UserBytes) / 1e6, "load_seconds": l.seconds,
		"writes_per_second": float64(n) / l.seconds, "write_amplification": s.WriteAmplification(),
		"flush_mb": float64(s.FlushBytes) / 1e6, "compact_mb": float64(s.CompactBytes) / 1e6,
		"flushes": s.Flushes, "compactions": s.Compactions, "tables": l.db.Tables(), "levels": l.db.Shape().Files,
		"table_mb": float64(l.db.TableBytes()) / 1e6, "space_amplification": float64(l.db.TableBytes()) / live,
	}
}

func strategies(n int) any {
	var rows []row
	for _, strategy := range []string{"none", "tiered", "leveled"} {
		opt := lsm.DefaultOptions()
		opt.Strategy = strategy
		l := load(opt, n, n/2, 1)
		r := describe(l, n)
		r["strategy"] = strategy
		r["read_present"] = reads(l.db, 50000, n/2, true)
		r["read_absent"] = reads(l.db, 50000, n/2, false)
		opt.BloomBitsPerKey = 0
		l.close()
		l = load(opt, n, n/2, 1)
		r["read_present_no_filter"] = reads(l.db, 50000, n/2, true)
		r["read_absent_no_filter"] = reads(l.db, 50000, n/2, false)
		l.close()
		rows = append(rows, r)
		fmt.Printf("  %-8s write amp %.2f, %d tables\n", strategy, r["write_amplification"], r["tables"])
	}
	return rows
}

func bloomSweep(n int) any {
	var rows []row
	var base float64
	for _, bits := range []int{0, 2, 4, 6, 8, 10, 15, 20} {
		opt := lsm.DefaultOptions()
		opt.Strategy, opt.BloomBitsPerKey = "tiered", bits
		l := load(opt, n, n/2, 1)
		r := row{"bits_per_key": bits, "tables": l.db.Tables(), "table_mb": float64(l.db.TableBytes()) / 1e6,
			"read_absent": reads(l.db, 50000, n/2, false), "read_present": reads(l.db, 50000, n/2, true)}
		if bits == 0 {
			base = float64(l.db.TableBytes())
		} else {
			r["theory_false_positive_rate"] = bloom.Theory(bits)
		}
		r["filter_space_percent"] = 100 * (float64(l.db.TableBytes()) - base) / base
		l.close()
		rows = append(rows, r)
	}
	return rows
}

func scaling(n int) any {
	var rows []row
	for _, strategy := range []string{"tiered", "leveled"} {
		for _, size := range []int{n / 16, n / 8, n / 4, n / 2, n, 2 * n} {
			opt := lsm.DefaultOptions()
			opt.Strategy = strategy
			l := load(opt, size, size, 2) // mostly distinct keys: the data set really grows
			r := describe(l, size)
			r["strategy"] = strategy
			r["read_absent"] = reads(l.db, 20000, size, false)
			l.close()
			rows = append(rows, r)
		}
	}
	return rows
}

func knobs(n int) any {
	var rows []row
	for _, fan := range []int{2, 4, 8} {
		opt := lsm.DefaultOptions()
		opt.Strategy, opt.Fanout, opt.BloomBitsPerKey = "tiered", fan, 0
		l := load(opt, n, n/2, 1)
		r := describe(l, n)
		r["strategy"], r["knob"], r["value"] = "tiered", "files merged at once", fan
		r["read_absent"] = reads(l.db, 20000, n/2, false)
		l.close()
		rows = append(rows, r)
	}
	for _, mult := range []uint64{4, 10, 25} {
		opt := lsm.DefaultOptions()
		opt.LevelMultiplier, opt.BloomBitsPerKey = mult, 0
		l := load(opt, n, n/2, 1)
		r := describe(l, n)
		r["strategy"], r["knob"], r["value"] = "leveled", "size ratio between levels", mult
		r["read_absent"] = reads(l.db, 20000, n/2, false)
		l.close()
		rows = append(rows, r)
	}
	return rows
}

// durability measures what forcing every write to disk costs, and how long
// recovery from the log takes.
func durability(int) any {
	out := row{}
	for _, sync := range []bool{false, true} {
		opt := lsm.DefaultOptions()
		opt.SyncWAL = sync
		dir, _ := os.MkdirTemp("", "lsm-bench-")
		db, err := lsm.Open(dir, opt)
		check(err)
		n := 200000
		if sync {
			n = 2000
		}
		value := make([]byte, valueBytes)
		start := time.Now()
		for i := 0; i < n; i++ {
			check(db.Put(key(i), value))
		}
		check(db.Sync())
		name := map[bool]string{false: "buffered", true: "sync_every_write"}[sync]
		out[name+"_writes_per_second"] = float64(n) / time.Since(start).Seconds()
		db.Close()
		os.RemoveAll(dir)
	}
	opt := lsm.DefaultOptions()
	opt.MemtableBytes = 64 << 20 // keep everything in the log
	dir, _ := os.MkdirTemp("", "lsm-bench-")
	db, _ := lsm.Open(dir, opt)
	value := make([]byte, valueBytes)
	for i := 0; i < 300000; i++ {
		check(db.Put(key(i), value))
	}
	check(db.Sync())
	logMB := float64(db.Stats.WALBytes) / 1e6
	db.Close()
	start := time.Now()
	db, err := lsm.Open(dir, opt)
	check(err)
	out["recovery_log_mb"], out["recovery_seconds"], out["recovery_records"] = logMB, time.Since(start).Seconds(), 300000
	if v, err := db.Get(key(299999)); err != nil || len(v) != valueBytes {
		panic("recovery lost the last write")
	}
	db.Close()
	os.RemoveAll(dir)
	return out
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	out := flag.String("out", "results/results.json", "where to write results")
	only := flag.String("only", "", "comma-separated experiment names")
	n := flag.Int("n", 400000, "writes in the main experiments")
	flag.Parse()
	experiments := []struct {
		name string
		run  func(int) any
	}{{"strategies", strategies}, {"bloom", bloomSweep}, {"scaling", scaling}, {"knobs", knobs}, {"durability", durability}}
	results := map[string]any{}
	if data, err := os.ReadFile(*out); err == nil && *only != "" {
		json.Unmarshal(data, &results)
	}
	for _, e := range experiments {
		if *only != "" && !strings.Contains(","+*only+",", ","+e.name+",") {
			continue
		}
		start := time.Now()
		results[e.name] = e.run(*n)
		fmt.Printf("%s: %.1fs\n", e.name, time.Since(start).Seconds())
	}
	results["writes"] = *n
	results["value_bytes"] = valueBytes
	data, _ := json.MarshalIndent(results, "", " ")
	check(os.WriteFile(*out, data, 0o644))
}
