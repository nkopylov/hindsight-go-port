package queue

import "testing"

func TestAllowSQL(t *testing.T) {
	for _, c := range []struct {
		allow *Allow
		want  string
	}{
		{nil, ""},
		{&Allow{}, " AND false"},
		{&Allow{OperationTypes: []string{"retain"}}, " AND o.operation_type IN ('retain')"},
		{&Allow{OperationTypes: []string{"retain", "o'k"}},
			" AND o.operation_type IN ('retain', 'o''k')"},
	} {
		if got := c.allow.sql(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.allow, got, c.want)
		}
	}
	var none *Allow
	if !none.admits("consolidation") {
		t.Error("nil Allow refuses consolidation")
	}
	if (&Allow{OperationTypes: []string{"retain"}}).admits("consolidation") {
		t.Error("retain-only Allow admits consolidation")
	}
}
