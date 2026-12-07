//go:build integration

package engine

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
)

func TestHealthCheck(t *testing.T) {
	ctx := context.Background()
	p, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, p, apikey.None{Schema: "public"}, clock.Real{})
	h := e.HealthCheck(ctx)
	keys := h.Keys()
	want := []string{"status", "database", "db_acquire_ms", "db_pool_waiting", "db_pool_in_use", "db_pool_max", "db_pool_idle"}
	if len(keys) != len(want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys %v, want %v", keys, want)
		}
	}
	if v, _ := h.Get("status"); v != "healthy" {
		t.Fatalf("status %v", v)
	}
	if v, _ := h.Get("db_pool_max"); v != 3 {
		t.Fatalf("db_pool_max %v", v)
	}
	if v, _ := h.Get("db_pool_in_use"); v != 0 {
		t.Fatalf("db_pool_in_use %v (the probe's own connection must be released first)", v)
	}

	e.Close()
	h = e.HealthCheck(ctx)
	if v, _ := h.Get("status"); v != "unhealthy" {
		t.Fatalf("closed pool: status %v", v)
	}
	if v, _ := h.Get("database"); v != "error" {
		t.Fatalf("closed pool: database %v", v)
	}
}
