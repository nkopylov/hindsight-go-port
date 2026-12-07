package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHsdumpSHA256IgnoresLabels(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(d, "memory_units.jsonl"), []byte("{\"x\":1}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(a, "labels.json"), []byte(`{"u1":"M1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "labels.json"), []byte(`{"u2":"M1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ha, err := hsdumpSHA256(a)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hsdumpSHA256(b)
	if err != nil {
		t.Fatal(err)
	}
	if ha != hb {
		t.Fatalf("labels.json changed the hash: %s vs %s", ha, hb)
	}
	if err := os.WriteFile(filepath.Join(b, "memory_units.jsonl"), []byte("{\"x\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hb, _ = hsdumpSHA256(b); ha == hb {
		t.Fatal("content change kept the hash")
	}
}

func TestUpdateSnapshotLockKeepsOthers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "snapshots.lock")
	if err := updateSnapshotLock(p, "a", &snapshotEntry{File: "a.dump", DumpSHA256: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := updateSnapshotLock(p, "b", &snapshotEntry{File: "b.dump", DumpSHA256: "2"}); err != nil {
		t.Fatal(err)
	}
	lock, err := readSnapshotLock(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(lock.Snapshots) != 2 || lock.Snapshots["a"].DumpSHA256 != "1" || lock.Snapshots["b"].File != "b.dump" {
		t.Fatalf("lock: %+v", lock.Snapshots)
	}
}
