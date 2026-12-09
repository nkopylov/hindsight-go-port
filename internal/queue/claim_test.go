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
		{&Allow{OperationTypes: []string{"retain", "graph_maintenance"}, WithoutPayloadKeys: []string{"_file_metadata", "o'k"}},
			" AND o.operation_type IN ('retain', 'graph_maintenance') AND NOT (o.task_payload ? '_file_metadata') AND NOT (o.task_payload ? 'o''k')"},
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
