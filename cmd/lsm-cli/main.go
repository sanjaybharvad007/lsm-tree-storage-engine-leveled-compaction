// Command lsm-cli is a small shell around the storage engine.
//
//	lsm-cli -dir ./data put name Ada
//	lsm-cli -dir ./data get name
//	lsm-cli -dir ./data del name
//	lsm-cli -dir ./data stats
//	lsm-cli -dir ./data compact
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sanjaybharvad007/lsm-tree-storage-engine-leveled-compaction/internal/lsm"
)

func main() {
	dir := flag.String("dir", "data", "database directory")
	strategy := flag.String("strategy", "leveled", "leveled, tiered or none")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: lsm-cli [-dir d] put KEY VALUE | get KEY | del KEY | stats | compact")
		os.Exit(2)
	}
	opt := lsm.DefaultOptions()
	opt.Strategy, opt.SyncWAL = *strategy, true
	db, err := lsm.Open(*dir, opt)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer db.Close()
	switch {
	case args[0] == "put" && len(args) == 3:
		err = db.Put([]byte(args[1]), []byte(args[2]))
	case args[0] == "get" && len(args) == 2:
		var v []byte
		if v, err = db.Get([]byte(args[1])); err == nil {
			fmt.Println(string(v))
		}
	case args[0] == "del" && len(args) == 2:
		err = db.Delete([]byte(args[1]))
	case args[0] == "compact":
		err = db.CompactAll()
	case args[0] == "stats":
		s := db.Shape()
		fmt.Printf("%d table files, %d bytes; files per level %v\n", db.Tables(), db.TableBytes(), s.Files)
	default:
		err = fmt.Errorf("unknown command %q", args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
