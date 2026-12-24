package oauthstore

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func TestLockWaitsForAnotherProcess(t *testing.T) {
	store := filepath.Join(t.TempDir(), "auth.json")
	// flock belongs to the open file, so a second one stands for a second process.
	peer, err := os.Create(filepath.Join(filepath.Dir(store), "auth.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	fd := int(peer.Fd())
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	_, err = Lock(t.Context(), store, 0, "test store")
	if llm.PyClassOf(err) != "TimeoutError" || err.Error() != "Timed out waiting for the test store lock" {
		t.Errorf("held by a peer: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, store, time.Minute, "test store"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled: %v", err)
	}
	time.AfterFunc(200*time.Millisecond, func() { _ = unix.Flock(fd, unix.LOCK_UN) })
	release, err := Lock(t.Context(), store, time.Minute, "test store")
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Errorf("a peer got the lock too: %v", err)
	}
	release()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Errorf("not released: %v", err)
	}
}

func TestLockWithoutAWritableStore(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "auth.json")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	release, err := Lock(t.Context(), store, time.Second, "test store")
	if err != nil {
		t.Fatalf("read-only directory: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, store, time.Second, "test store"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the lock of this process does not hold: %v", err)
	}
	release()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A peer's lock file that we may not open: the peer may hold it.
	if err := os.WriteFile(filepath.Join(dir, "auth.lock"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(t.Context(), store, time.Second, "test store"); !errors.Is(err, syscall.EACCES) {
		t.Errorf("unwritable lock file: %v", err)
	}
}

func TestWriteKeepsTheOldFileOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := Write(path, ".auth.*.tmp", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	if err := os.Mkdir(filepath.Join(dir, "taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(dir, "taken"), ".auth.*.tmp", []byte("two")); err == nil {
		t.Error("a directory was replaced")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("a temporary file is left: %v", entries)
	}
	if err := Write(filepath.Join(dir, "missing", "auth.json"), ".auth.*.tmp", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory: %v", err)
	}
}
