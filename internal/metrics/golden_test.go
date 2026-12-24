package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

const goldenDir = "../../testdata/golden/metrics"

// goldenSettings is the environment each golden file was made with.
var goldenSettings = map[string][]string{
	"default.prom": nil,
	"labels.prom": {"HINDSIGHT_API_METRICS_INCLUDE_TENANT=true", "HINDSIGHT_API_METRICS_INCLUDE_BANK_ID=true",
		"HINDSIGHT_API_METRICS_BACKLOG_ENABLED=true", "HINDSIGHT_API_RECALL_DIAGNOSTIC_PHASES=false"},
}

type goldenCall struct {
	Operation, Outcome, Source, Budget, Provider, Model, Scope, Phase, Method, Endpoint string
	BankID                                                                              string `json:"bank_id"`
	MaxTokens                                                                           int    `json:"max_tokens"`
	Duration, Seconds                                                                   float64
	WaitSeconds                                                                         float64 `json:"wait_seconds"`
	InputTokens                                                                         int64   `json:"input_tokens"`
	OutputTokens                                                                        int64   `json:"output_tokens"`
	CachedTokens                                                                        int64   `json:"cached_input_tokens"`
	ThoughtsTokens                                                                      int64   `json:"thoughts_tokens"`
	Success, Diagnostic                                                                 bool
	Units                                                                               int `json:"memory_unit_count"`
	Calls, Status, Size, Idle, Min, Max                                                 int
	FailureClass                                                                        string `json:"failure_class"`
	ErrorType                                                                           string `json:"error_type"`
	Operations, Unconsolidated, Failed                                                  [][]any
}

func secs(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func replay(t *testing.T, r *Registry, backlogOn bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenDir, "calls.json"))
	if err != nil {
		t.Fatal(err)
	}
	var calls [][2]json.RawMessage
	if err := json.Unmarshal(b, &calls); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, raw := range calls {
		var fn string
		var c goldenCall
		if err := json.Unmarshal(raw[0], &fn); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw[1], &c); err != nil {
			t.Fatal(err)
		}
		switch fn {
		case "record_operation_result":
			r.RecordOperation(ctx, Operation{Name: c.Operation, Source: c.Source, BankID: c.BankID, Budget: c.Budget,
				MaxTokens: c.MaxTokens, Duration: secs(c.Duration), Outcome: Outcome(c.Outcome)})
		case "record_llm_call":
			r.RecordLLMCall(ctx, LLMCall{Provider: c.Provider, Model: c.Model, Scope: c.Scope, Duration: secs(c.Duration),
				InputTokens: c.InputTokens, OutputTokens: c.OutputTokens, CachedTokens: c.CachedTokens,
				ThoughtsTokens: c.ThoughtsTokens, Success: c.Success})
		case "record_retain_document":
			r.RecordRetainDocument(ctx, c.BankID, c.Units)
		case "record_db_acquire_wait":
			r.BeginAcquire()
			r.EndAcquire(ctx, secs(c.WaitSeconds), true)
		case "record_retain_phase":
			r.recordRetainPhase(ctx, c.Phase, secs(c.Seconds), c.Calls)
		case "record_knowledge_ingest_phase":
			r.RecordKnowledgeIngestPhase(ctx, c.Phase, secs(c.Seconds), c.Calls)
		case "record_knowledge_search_phase":
			r.RecordKnowledgeSearchPhase(ctx, c.Phase, secs(c.Seconds))
		case "record_recall_phase":
			r.RecordRecallPhase(ctx, c.Phase, secs(c.Seconds), c.Diagnostic)
		case "record_consolidation_batch_failure":
			r.RecordConsolidationBatchFailure(ctx, c.FailureClass, c.ErrorType)
		case "record_http_request":
			r.Begin(c.Method, c.Endpoint)(context.Background(), c.Status)
		case "set_db_pool":
			r.SetPool(func() PoolStat { return PoolStat{Size: c.Size, Idle: c.Idle, Min: c.Min, Max: c.Max} })
		case "backlog":
			if !backlogOn {
				continue
			}
			memories := func(rows [][]any) (out []MemoryCount) {
				for _, m := range rows {
					out = append(out, MemoryCount{Schema: m[0].(string), BankID: m[1].(string), N: int(m[2].(float64))})
				}
				return out
			}
			bl := Backlog{Unconsolidated: memories(c.Unconsolidated), FailedConsolidated: memories(c.Failed)}
			for _, o := range c.Operations {
				bl.Operations = append(bl.Operations, OperationCount{Schema: o[0].(string), Type: o[1].(string),
					Status: o[2].(string), BankID: o[3].(string), N: int(o[4].(float64))})
			}
			r.SetBacklog(bl)
		default:
			t.Fatalf("no replay of %s", fn)
		}
	}
}

// lines is the exposition with one line per family header and sample, sorted; values that differ
// between two runs of one server are left out.
func lines(t *testing.T, text []byte) []string {
	t.Helper()
	p := expfmt.NewTextParser(model.UTF8Validation)
	families, err := p.TextToMetricFamilies(bytes.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for name, f := range families {
		out = append(out, fmt.Sprintf("%s %s %q", name, f.GetType(), f.GetHelp()))
		measured := name == "hindsight_http_duration_seconds" || strings.HasPrefix(name, "hindsight_process_")
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				if name == "target_info" && (l.GetName() == "service_instance_id" || strings.HasPrefix(l.GetName(), "telemetry_sdk_")) {
					continue
				}
				labels[l.GetName()] = l.GetValue()
			}
			var keys []string
			for _, k := range slices.Sorted(maps.Keys(labels)) {
				keys = append(keys, fmt.Sprintf("%s=%q", k, labels[k]))
			}
			out = append(out, fmt.Sprintf("%s{%s} %s", name, strings.Join(keys, ","), value(f.GetType(), m, measured)))
		}
	}
	sort.Strings(out)
	return out
}

func value(kind dto.MetricType, m *dto.Metric, measured bool) string {
	switch {
	case kind == dto.MetricType_HISTOGRAM:
		var b strings.Builder
		for _, q := range m.GetHistogram().GetBucket() {
			fmt.Fprintf(&b, "%g", q.GetUpperBound())
			if !measured {
				fmt.Fprintf(&b, ":%d", q.GetCumulativeCount())
			}
			b.WriteByte(' ')
		}
		if !measured {
			fmt.Fprintf(&b, "sum %.9g ", m.GetHistogram().GetSampleSum())
		}
		return fmt.Sprintf("%scount %d", b.String(), m.GetHistogram().GetSampleCount())
	case measured:
		return ""
	case kind == dto.MetricType_COUNTER:
		return fmt.Sprint(m.GetCounter().GetValue())
	}
	return fmt.Sprint(m.GetGauge().GetValue())
}

func diff(want, got []string) string {
	var b strings.Builder
	for _, l := range want {
		if !slices.Contains(got, l) {
			b.WriteString("- " + l + "\n")
		}
	}
	for _, l := range got {
		if !slices.Contains(want, l) {
			b.WriteString("+ " + l + "\n")
		}
	}
	return b.String()
}

// portable drops the series whose shape depends on the operating system.
func portable(l []string) []string {
	return slices.DeleteFunc(l, func(s string) bool {
		return strings.HasPrefix(s, "process_") || runtime.GOOS == "linux" && strings.HasPrefix(s, "hindsight_process_open_fds{")
	})
}

func exposition(t *testing.T, env []string) []byte {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_PROVIDER=none"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	r := NewWith(FromConfig(ServiceAPI, &cfg.Static))
	replay(t, r, cfg.Static.MetricsBacklogEnabled)
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestExpositionGolden compares names, HELP, TYPE, labels, buckets and values with what the
// reference exposes after the same calls (tools/pyoracle/metrics_golden.py).
func TestExpositionGolden(t *testing.T) {
	for file, env := range goldenSettings {
		t.Run(file, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join(goldenDir, file))
			if err != nil {
				t.Fatal(err)
			}
			if d := diff(portable(lines(t, golden)), portable(lines(t, exposition(t, env)))); d != "" {
				t.Errorf("exposition differs (- reference, + port):\n%s", d)
			}
		})
	}
}

// TestExpositionOracle runs the reference itself: HS_ORACLE=1 HS_REF_PY=<python with hindsight_api>.
func TestExpositionOracle(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	for file, env := range goldenSettings {
		t.Run(file, func(t *testing.T) {
			calls, err := os.Open(filepath.Join(goldenDir, "calls.json"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = calls.Close() }()
			cmd := exec.Command(os.Getenv("HS_REF_PY"), "../../tools/pyoracle/metrics_golden.py")
			cmd.Env = append(append(os.Environ(), "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_RERANKER_PROVIDER=rrf"), env...)
			cmd.Stdin, cmd.Stderr = calls, os.Stderr
			reference, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if d := diff(portable(lines(t, reference)), portable(lines(t, exposition(t, env)))); d != "" {
				t.Errorf("exposition differs (- reference, + port):\n%s", d)
			}
		})
	}
}
