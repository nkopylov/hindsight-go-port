//go:build integration

package pool

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbconn"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// The password of the role changes while the pool is open: open connections stay, new ones take the new password.
func TestPasswordChangesWhileThePoolIsOpen(t *testing.T) {
	ctx := context.Background()
	base := dbtest.URL(t)
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	role := fmt.Sprintf("hs_rotating_%d", os.Getpid())
	file := filepath.Join(t.TempDir(), "password")
	setPassword := func(pw, printed string) {
		t.Helper()
		if _, err := admin.Exec(ctx, "ALTER ROLE "+role+" PASSWORD '"+pw+"'"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(printed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP ROLE "+role) }()
	setPassword("first", "first")
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "stale")
	dbconn.UseCommand([]string{"cat", file})
	defer dbconn.UseCommand(nil)

	p, err := Open(ctx, Options{URL: u.String(), MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	first, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	setPassword("second", "second")
	dbconn.UseCommand([]string{"cat", file}) // the minute the first password is kept for is over
	second, err := p.Acquire(ctx)
	if err != nil {
		t.Fatalf("after the change: %v", err)
	}
	defer second.Release()
	var n int
	if err := first.QueryRow(ctx, "SELECT 1").Scan(&n); err != nil {
		t.Errorf("the connection from before: %v", err)
	}
	conn, err := dbconn.Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("a direct connection: %v", err)
	}
	_ = conn.Close(ctx)
	setPassword("third", "wrong")
	dbconn.UseCommand([]string{"cat", file})
	if _, err := p.Acquire(ctx); err == nil || !strings.Contains(err.Error(), "28P01") {
		t.Errorf("a wrong password: %v", err)
	}
}
