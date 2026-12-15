package lsm

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A crash is a process that stops without closing: reopen from the files
// as they are. Synced writes must survive, with the log's tail torn off.
func TestCrashRecovery(t *testing.T) {
	dir, opt := t.TempDir(), small("leveled")
	db, _ := Open(dir, opt)
	model := map[string]string{}
	for i := 0; i < 3000; i++ {
		v := fmt.Sprintf("value-%d", i)
		db.Put(key(i%1500), []byte(v))
		model[string(key(i%1500))] = v
	}
	if err := db.Sync(); err != nil {
		t.Fatal(err)
	}
	db.Put(key(9999), []byte("written but never synced"))
	// No Close. Tear the unsynced tail off the log, as a power cut would.
	walPath := filepath.Join(dir, "wal.log")
	db.log.Flush()
	info, _ := os.Stat(walPath)
	os.Truncate(walPath, info.Size()-5)
	again, err := Open(dir, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	verify(t, again, model, 1500)
	if _, err := again.Get(key(9999)); err != ErrNotFound {
		t.Fatalf("a torn record was recovered: %v", err)
	}
}

func TestOrphanFilesAreRemovedOnOpen(t *testing.T) {
	dir, opt := t.TempDir(), small("leveled")
	db, _ := Open(dir, opt)
	for i := 0; i < 2000; i++ {
		db.Put(key(i), []byte("v"))
	}
	db.Close()
	orphan := filepath.Join(dir, "999999.sst")
	os.WriteFile(orphan, []byte("left behind by a compaction that never finished"), 0o644)
	db, err := Open(dir, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("orphan file survived")
	}
	if v, err := db.Get(key(1234)); err != nil || string(v) != "v" {
		t.Fatalf("%q %v", v, err)
	}
}
