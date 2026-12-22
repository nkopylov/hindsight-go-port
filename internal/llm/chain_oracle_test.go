//go:build oracle

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type chainStep struct {
	At       float64  `json:"at"`
	Tools    bool     `json:"tools"`
	Check    bool     `json:"check"`
	Outcomes []string `json:"outcomes"`
}

type chainRow struct {
	Reply *string  `json:"reply"`
	Error string   `json:"error"`
	Calls []int    `json:"calls"`
	Logs  []string `json:"logs"`
}

func randomStrategy(r *rand.Rand, n int) config.LLMStrategy {
	s := config.LLMStrategy{Mode: []string{config.LLMFailover, config.LLMRoundRobin, config.LLMRoundRobin}[r.IntN(3)],
		CooldownSeconds: []int{0, 1, 60, 60, 1000, 7200}[r.IntN(6)]}
	if s.Mode == config.LLMRoundRobin && r.IntN(2) == 0 {
		for range n {
			s.Weights = append(s.Weights, 1+r.IntN(5))
		}
	}
	if r.IntN(12) == 0 {
		s.Mode, s.Weights, s.Routes = config.LLMMetadata, nil, []config.LLMRoute{{Key: "k", Value: "v", Member: 0}}
	}
	return s
}

// TestOracleChainOrder drives the original's MultiLLMProvider and the chain through the same random
// failures and clock: the members called, the reply or error, and the log lines.
func TestOracleChainOrder(t *testing.T) {
	o, err := oracle.Start(oracle.Options{Procs: 4})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	defer o.Close()
	l := captureLogs(t)
	r := rand.New(rand.NewPCG(20261222, 3))
	steps := 0
	for i := range 400 {
		n := 2 + r.IntN(3)
		s := randomStrategy(r, n)
		var script []chainStep
		at := 1.0
		for range 25 {
			at += []float64{0, 0.25, 1, 30, 61, 130, 4000}[r.IntN(7)]
			st := chainStep{At: at, Tools: r.IntN(3) == 0, Check: r.IntN(2) == 0}
			for range n {
				st.Outcomes = append(st.Outcomes, []string{"ok", "ok", "call", "fail", "fail", "bad", "empty", "blank", "toolong",
					"reset:" + strconv.Itoa(r.IntN(50))}[r.IntN(10)])
			}
			script = append(script, st)
		}
		var want []chainRow
		if err := o.CallInto(context.Background(), "llm.multi_llm", map[string]any{"members": n, "strategy": s, "steps": script}, &want); err != nil {
			t.Fatal(err)
		}
		rig := newChainRig(t, s, script[0].Outcomes...)
		for j, st := range script {
			steps++
			rig.at = time.Unix(1000, 0).Add(time.Duration(st.At * float64(time.Second)))
			row := chainRow{Calls: []int{}}
			for k, f := range rig.fakes {
				f.outcome = st.Outcomes[k]
				id := strconv.Itoa(k)
				switch kind, arg, _ := strings.Cut(f.outcome, ":"); {
				case kind == "fail":
					f.outcome = "fail:member " + id + " is down"
				case kind == "reset":
					f.outcome = "reset:" + arg
				case !st.Tools || kind != "empty" && kind != "blank" && kind != "call":
					if kind != "toolong" {
						f.outcome += " " + id
					}
				}
				f.onCall = func() { row.Calls = append(row.Calls, k) }
			}
			l.lines = []string{}
			var err error
			if st.Tools {
				tp := ToolCallParams{}
				if st.Check {
					tp.AcceptReply = func(r *ToolCallResult) bool { return r.Content == nil || !strings.HasPrefix(*r.Content, "bad") }
				}
				var res *ToolCallResult
				if res, err = rig.CallWithTools(context.Background(), tp); err == nil {
					row.Reply = res.Content
					if res.Content != nil && *res.Content == "call" {
						text := "call " + strconv.Itoa(row.Calls[len(row.Calls)-1])
						row.Reply = &text
					}
				}
			} else {
				req := Request{}
				if st.Check {
					req.AcceptReply = func(r Result) bool { return !strings.HasPrefix(r.Content.(string), "bad") }
				}
				var res Result
				if res, err = rig.Call(context.Background(), req); err == nil {
					text := res.Content.(string)
					row.Reply = &text
				}
			}
			row.Error = chainErrorText(err)
			row.Logs = l.lines
			for k := range want[j].Logs {
				want[j].Logs[k] = resetText.Replace(want[j].Logs[k])
			}
			want[j].Error = resetText.Replace(want[j].Error)
			for k := range row.Logs {
				row.Logs[k] = strings.ReplaceAll(row.Logs[k], ": wrapped: ", ": ")
			}
			if !reflect.DeepEqual(row, want[j]) {
				g, _ := json.Marshal(row)
				w, _ := json.Marshal(want[j])
				t.Fatalf("case %d %+v step %d %+v:\n go     %s\n python %s", i, s, j, st, g, w)
			}
		}
	}
	t.Logf("%d requests over 400 chains, 0 differences", steps)
}

// resetText drops the member number the oracle puts in a reset's message.
var resetText = strings.NewReplacer("member 0 resets", "reset", "member 1 resets", "reset", "member 2 resets", "reset", "member 3 resets", "reset")

func chainErrorText(err error) string {
	var long *OutputTooLongError
	var reset *RateLimitResetError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &long):
		return "OutputTooLongError: " + long.Msg
	case errors.As(err, &reset):
		return "ProviderRateLimitResetError: " + reset.Msg
	}
	return "RuntimeError: " + err.Error()
}

func TestOracleMetadataRoutes(t *testing.T) {
	o, err := oracle.Start(oracle.Options{Procs: 4})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	defer o.Close()
	r := rand.New(rand.NewPCG(20261222, 4))
	actual := []string{`"gold"`, `"Gold"`, `1`, `1.0`, `1e22`, `true`, `false`, `null`, `{}`, `{"gold": 1}`, `[]`, `["a", "gold"]`, `[[true], 1.5]`, `""`, `"1"`, `-0.0`,
		`123456789012345678901234567890`, `NaN`, `"é"`}
	want := []string{"gold", "Gold", "1", "1.0", "1e+22", "true", "TRUE", "True", "false", "None", "null", "", "1.5", "-0.0", "nan", "123456789012345678901234567890", "é", "{}"}
	routed := 0
	for range 2000 {
		s := config.LLMStrategy{Mode: config.LLMMetadata, CooldownSeconds: 60}
		for range 1 + r.IntN(4) {
			s.Routes = append(s.Routes, config.LLMRoute{Key: []string{"a", "b"}[r.IntN(2)], Value: want[r.IntN(len(want))], Member: r.IntN(3)})
		}
		text := `{"a": ` + actual[r.IntN(len(actual))] + `, "b": ` + actual[r.IntN(len(actual))] + `}`
		if r.IntN(10) == 0 {
			text = `{}`
		}
		var py *int
		if err := o.CallInto(context.Background(), "llm.multi_llm_route", map[string]any{"members": 3, "strategy": s, "metadata": text}, &py); err != nil {
			t.Fatal(err)
		}
		v, err := pyjson.LoadsString(text)
		if err != nil {
			t.Fatal(err)
		}
		rig := newChainRig(t, s, "a", "b", "c")
		got := rig.RouteFor(v.(*pyjson.OrderedMap))
		if py == nil && got != rig.Provider || py != nil && got != rig.chain.members[*py] {
			t.Errorf("%s with %+v: go %s, python %v", text, s.Routes, got.Name, py)
		}
		if py != nil {
			routed++
		}
	}
	t.Logf("2000 items, %d routed", routed)
}
