//go:build integration

package worker

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
)

func TestScanOfManySchemas(t *testing.T) {
	ctx := context.Background()
	db, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	exec := func(sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const n = 2*schemasPerScan + 3
	var schemas []string
	want := map[string]bool{}
	for i := range n {
		name := fmt.Sprintf("worker_scan_it_%d", i)
		schemas = append(schemas, name)
		exec("DROP SCHEMA IF EXISTS " + name + " CASCADE")
		if i == 60 {
			continue // a tenant without a schema must not hide the others of its chunk
		}
		exec("CREATE SCHEMA " + name)
		defer exec("DROP SCHEMA " + name + " CASCADE")
		exec("CREATE TABLE " + name + ".async_operations (status text, task_payload jsonb)")
		switch i % 4 {
		case 0:
			exec("INSERT INTO " + name + ".async_operations VALUES ('pending', '{}'), ('pending', '{}')")
			want[name] = true
		case 1:
			exec("INSERT INTO " + name + ".async_operations VALUES ('pending', NULL), ('completed', '{}')")
		}
	}
	missing := false
	p := &Poller{Pool: db, routine: &missing}
	got, err := p.scanActive(ctx, c.Conn, schemas)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("%v (%v), want %v", got, err, want)
	}
	loop := map[string]bool{}
	scanOneByOne(ctx, c.Conn, schemas, loop)
	if !maps.Equal(got, loop) {
		t.Fatalf("%v, one by one %v", got, loop)
	}
}
