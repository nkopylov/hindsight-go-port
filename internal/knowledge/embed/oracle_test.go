//go:build oracle

package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// Every provider's requests, vectors and errors equal the original's, against the same server.
func TestOracleEmbed(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 3})
	s := newStub(t)
	r := oracletest.Rand(t)
	n := max(oracletest.N()/len(testedProviders), 1)
	for _, provider := range testedProviders {
		t.Run(provider, func(t *testing.T) {
			errs, wrong, requests := 0, 0, 0
			for i := range n {
				c := genCase(r, provider)
				pyRoom, goRoom := fmt.Sprintf("py-%s-%d", provider, i), fmt.Sprintf("go-%s-%d", provider, i)
				pyURL, goURL := s.room(pyRoom, c.plan), s.room(goRoom, c.plan)
				raw, err := pool.Call(context.Background(), "knowledge.embed", map[string]any{"env": c.environ(pyURL, s.key), "memory": c.memory, "calls": c.calls})
				if err != nil {
					t.Fatalf("case %d %+v: %v", i, c.env, err)
				}
				var py result
				if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), pyURL, goURL)), &py); err != nil {
					t.Fatal(err)
				}
				g := c.play(t, c.environ(goURL, s.key))
				pyReqs, goReqs := s.take(pyRoom), s.take(goRoom)
				requests += len(goReqs)
				for _, cl := range g.Calls {
					if cl.Error != nil {
						errs++
					}
				}
				if err := compareResults(c, py, g, pyReqs, goReqs); err != nil {
					t.Errorf("case %d env %v plan %+v: %v\nmodel %q", i, c.env, c.plan, err, g.Model)
					if wrong++; wrong >= 5 {
						t.FailNow()
					}
				}
			}
			t.Logf("%d cases, %d requests, %d failed calls, %d mismatches", n, requests, errs, wrong)
		})
	}
}
