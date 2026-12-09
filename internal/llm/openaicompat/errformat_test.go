package openaicompat

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func TestStatusErrorFormatTable(t *testing.T) {
	data, err := os.ReadFile("../../../testdata/errors/class_map.tsv")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[1:] {
		f := strings.Split(line, "\t")
		if f[1] != "openaicompat" {
			continue
		}
		var spec struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		}
		var want string
		if err := json.Unmarshal([]byte(f[4]), &spec); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(f[5]), &want); err != nil {
			t.Fatal(err)
		}
		_, se := newAPIStatus(spec.Status, nil, []byte(spec.Body))
		if got := pyerrors.FormatTaskError(se); got != want {
			t.Errorf("%s: go %q, python %q", f[0], got, want)
		}
		n++
	}
	if n < 10 {
		t.Fatalf("only %d openai rows", n)
	}
}
