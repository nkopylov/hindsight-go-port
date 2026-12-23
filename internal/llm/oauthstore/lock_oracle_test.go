//go:build oracle

package oauthstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// The reference, in its own process, and the port exclude each other from a credential file.
func TestOracleLock(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 1})
	store := filepath.Join(t.TempDir(), "auth.json")
	held := filepath.Join(filepath.Dir(store), "auth.held")
	take := func(timeout, hold int) error {
		_, err := pool.Call(t.Context(), "signin.lock", map[string]any{"store": store, "timeout": timeout, "hold": hold})
		return err
	}
	done := make(chan error, 1)
	go func() { done <- take(1, 3) }()
	for {
		if _, err := os.Stat(held); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the reference is done before its lock was seen: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := Lock(t.Context(), store, time.Second, "test store"); err == nil {
		t.Error("the port took a lock that the reference holds")
	}
	release, err := Lock(t.Context(), store, 30*time.Second, "test store")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(held); err == nil {
		t.Error("the reference still held the lock")
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	var oe *oracle.Error
	if err := take(1, 0); !errors.As(err, &oe) || oe.Class != "TimeoutError" || oe.Msg != "Timed out waiting for the test store lock" {
		t.Errorf("the reference, while the port holds the lock: %v", err)
	}
	release()
	if err := take(1, 0); err != nil {
		t.Errorf("after the release: %v", err)
	}
}
