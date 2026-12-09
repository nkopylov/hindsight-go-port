package recallcmp

import "testing"

func TestUnquoteSchema(t *testing.T) {
	for in, want := range map[string]string{
		`SELECT kind FROM "public".banks WHERE bank_id = $1`: `SELECT kind FROM public.banks WHERE bank_id = $1`,
		`SELECT kind FROM public.banks`:                      `SELECT kind FROM public.banks`,
		`SELECT "Name" FROM "Tenant".banks`:                  `SELECT "Name" FROM "Tenant".banks`,
	} {
		if got := unquoteSchema(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}
