package fq

import (
	"context"
	"testing"
)

func TestNames(t *testing.T) {
	n := Names{Configured: "public"}
	ctx := context.Background()
	tenant := WithSchema(ctx, `Ten"ant`)
	for _, c := range []struct{ got, want string }{
		{n.Schema(ctx), "public"},
		{n.Schema(tenant), `Ten"ant`},
		{n.Table(ctx, "banks"), `"public".banks`},
		{n.Table(tenant, "banks"), `"Ten""ant".banks`},
		{n.StoreTable(tenant, "memory_units"), `"Ten""ant".memory_units`},
		{n.Routine("banks_needing_consolidation"), `"public".banks_needing_consolidation`},
		{Names{}.Routine("r"), `"public".r`},
		{Names{Configured: "hs"}.Routine("r"), `"hs".r`},
		{TableExplicit("async_operations", "tenant_a"), `"tenant_a".async_operations`},
		{TableExplicit("async_operations", ""), "async_operations"},
		{StoreTableExplicit("chunks", "s"), `"s".chunks`},
		{CurrentSchema(ctx), ""},
		{CurrentSchema(tenant), `Ten"ant`},
	} {
		if c.got != c.want {
			t.Errorf("got %s, want %s", c.got, c.want)
		}
	}
}

func TestStoreTableGuard(t *testing.T) {
	for _, f := range []func(){
		func() { Names{Configured: "public"}.Table(context.Background(), "documents") },
		func() { TableExplicit("memory_units", "public") },
	} {
		func() {
			defer func() {
				e, ok := recover().(StoreTableAccessError)
				if !ok {
					t.Fatalf("no StoreTableAccessError panic")
				}
				if e.Error() != "'"+e.Table+"' belongs to the memories store; go through get_memories() instead of SQL (#4969)" {
					t.Errorf("message %q", e.Error())
				}
			}()
			f()
		}()
	}
}
