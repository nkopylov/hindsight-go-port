package scenario

import "testing"

func TestCapturePath(t *testing.T) {
	body := []byte(`{"operation_id": "p", "child_operations": [{"operation_id": "c1"}, {"operation_id": "c2", "n": 3}]}`)
	for path, want := range map[string]string{
		"operation_id":                    "p",
		"child_operations.1.operation_id": "c2",
		"child_operations.1.n":            "3",
	} {
		if got, err := capture(body, path); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", path, got, err, want)
		}
	}
	for _, path := range []string{"child_operations.2.operation_id", "child_operations.x", "operation_id.0", "missing"} {
		if _, err := capture(body, path); err == nil {
			t.Errorf("%s: want an error", path)
		}
	}
}
