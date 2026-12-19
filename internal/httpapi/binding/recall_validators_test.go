package binding

import "testing"

func TestRecallQueryNotEmpty(t *testing.T) {
	for _, q := range []string{"", "   ", "\n\t "} {
		if _, errs := recallQueryNotEmpty(nil, q); len(errs) != 1 || errs[0].Msg != "Value error, query must not be blank" {
			t.Errorf("%q: %+v", q, errs)
		}
	}
	for _, q := range []string{"?", "...", "\U0001F44D", "Alice?"} {
		if _, errs := recallQueryNotEmpty(nil, q); len(errs) != 0 {
			t.Errorf("%q rejected: %+v", q, errs)
		}
	}
}
