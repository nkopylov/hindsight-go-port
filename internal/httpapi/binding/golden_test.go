package binding_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding/g4"
)

type goldenEntry struct {
	g4.Case
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    *string           `json:"body"`
	} `json:"response"`
}

type goldenFile struct {
	Route int           `json:"route"`
	Cases []goldenEntry `json:"cases"`
}

const goldenDir = "../../../testdata/golden/422"

// TestGolden422 replays the reference's recorded answers to the G4 suite (tools/g4capture) against
// the Go router, middleware and binding with stub endpoints. A request binding lets through must
// not be one the reference refused while routing or binding; otherwise status, headers and string
// details must be equal, and list details equal in [{type, loc}]. msg agreement is reported per
// error type.
func TestGolden422(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(goldenDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != len(g4.PhaseRoutes()) {
		t.Fatalf("%d golden files for %d phase-1 routes: rerun go run ./tools/g4capture", len(paths), len(g4.PhaseRoutes()))
	}
	h := goServer(t)
	cases, mismatches, lists, full, reachedN := 0, 0, 0, 0, 0
	handlerStatus := map[int]int{}
	msgTotal, msgSame := map[string]int{}, map[string]int{}
	for _, p := range paths {
		t.Run(strings.TrimSuffix(filepath.Base(p), ".json"), func(t *testing.T) {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var g goldenFile
			if err := json.Unmarshal(data, &g); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			for _, e := range g.Cases {
				cases++
				py := response{Status: e.Response.Status, Headers: e.Response.Headers}
				if e.Response.Body != nil {
					py.Body = *e.Response.Body
				}
				gor := serveGo(h, e.Case)
				if strings.HasSuffix(e.Name, "=huge") && py.Body == "Internal Server Error" {
					continue // bound; the database driver refuses it
				}
				v := compare(py, gor)
				if gor.Status == reached {
					reachedN++
					if py.Status/100 != 2 {
						handlerStatus[py.Status]++
					}
				}
				if v.listDetail {
					lists++
					if v.fullOK {
						full++
					}
				}
				for i, typ := range v.types {
					msgTotal[typ]++
					if v.msgSame[i] {
						msgSame[typ]++
					}
				}
				if !v.ok {
					mismatches++
					t.Errorf("%s %s %s %s?%s: %s", filepath.Base(p), e.Name, e.Method, e.Path, e.Query, v.why)
				}
			}
		})
	}
	types := make([]string, 0, len(msgTotal))
	for k := range msgTotal {
		types = append(types, k)
	}
	sort.Strings(types)
	var parts []string
	all, same := 0, 0
	for _, k := range types {
		parts = append(parts, fmt.Sprintf("%s %d/%d", k, msgSame[k], msgTotal[k]))
		all += msgTotal[k]
		same += msgSame[k]
	}
	t.Logf("%d routes, %d cases: %d reached the endpoint (non-2xx from the reference's handlers by status: %v), %d list-detail 422s (%d byte-equal), %d mismatches",
		len(paths), cases, reachedN, handlerStatus, lists, full, mismatches)
	t.Logf("msg equal %d/%d (%.1f%%) over %d error types: %s", same, all, 100*float64(same)/float64(max(all, 1)),
		len(types), strings.Join(parts, ", "))
	if slices.ContainsFunc(types, func(k string) bool { return msgSame[k] != msgTotal[k] }) {
		t.Log("msg differences need a DV-05 row in docs/deviations.md")
	}
}
