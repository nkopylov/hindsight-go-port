package documents

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
)

// The expected texts are the reference server's JSON for a datetime field read from the input
// string, captured from the reference venv.
func TestParsePydanticDatetime(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"2026-02-20T21:34:00+00:00", `"2026-02-20T21:34:00Z"`},
		{"2026-02-20T21:34:00Z", `"2026-02-20T21:34:00Z"`},
		{"2026-02-20T21:34:00.123456Z", `"2026-02-20T21:34:00.123456Z"`},
		{"2026-02-20T21:34:00", `"2026-02-20T21:34:00"`},
		{"2026-02-20T21:34:00.5+01:00", `"2026-02-20T21:34:00.500000+01:00"`},
		{"2026-02-20 21:34:00Z", `"2026-02-20T21:34:00Z"`},
	} {
		tm, naive, err := parsePydanticDatetime(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		b, _ := apiresp.PydanticTime{Time: tm, Naive: naive}.AppendJSON(nil)
		if string(b) != c.want {
			t.Errorf("%s: got %s, want %s", c.in, b, c.want)
		}
	}
	for _, bad := range []string{"", "yesterday", "2026-02-30T00:00:00Z", "2026-02-20T25:00:00Z"} {
		if _, _, err := parsePydanticDatetime(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}
