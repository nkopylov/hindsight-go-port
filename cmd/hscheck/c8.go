package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// C8 (07 §3.1, §3.3; 08 §3.3, §11.3; 14 §13.1; 17 §1): the reference starts under exact.env and
// exact-mock.env, every HINDSIGHT_API_* knob resolves to the profile's value (1e9 intervals too),
// the worker runs max_slots=1 with no reservation and one shared slot, chat retries stay at 3.

type c8Mismatch struct {
	Env   string `json:"env"`
	Raw   string `json:"raw"`
	Field string `json:"field"`
	Value any    `json:"value"`
}

type c8Profile struct {
	Profile     string          `json:"profile"`
	Config      json.RawMessage `json:"hindsight_config"`
	Checked     int             `json:"vars_checked"`
	Mismatches  []c8Mismatch    `json:"mismatches"`
	Unmapped    []string        `json:"vars_without_same_named_field"`
	Fields      map[string]any  `json:"fields"`
	FieldIssues []string        `json:"field_issues"`
	BankConfig  json.RawMessage `json:"bank_config"`
	BankIssues  []string        `json:"bank_config_issues"`
	PollLoop    string          `json:"poll_loop_line"`
	WorkerStats string          `json:"first_worker_stats_line"`
	WorkerOK    bool            `json:"worker_ok"`
}

type c8Details struct {
	Profiles []*c8Profile `json:"profiles"`
}

// c8Fields: resolved values the plan names (14 §9, H-3); per-operation chat retries unset = inherit 3.
var c8Fields = map[string]any{
	"worker_slot_reservations":             map[string]any{},
	"llm_max_retries":                      float64(3),
	"retain_llm_max_retries":               nil,
	"reflect_llm_max_retries":              nil,
	"consolidation_llm_max_retries":        nil,
	"mental_model_refresh_llm_max_retries": nil,
	"query_analyzer_languages":             []any{"en", "ru", "de"},
}

// c8Bank: resolved bank config values that follow the profile.
var c8Bank = map[string]any{
	"consolidation_llm_parallelism": float64(1),
	"enable_text_search":            false,
	"enable_reranking":              false,
}

var (
	c8PollRe  = regexp.MustCompile(`starting polling loop \(max_slots=(\d+), reservations=\[([^\]]*)\], shared_pool=(\d+)\)`)
	c8StatsRe = regexp.MustCompile(`\[WORKER_STATS\] worker=\S+ slots=(\d+)/(\d+) \| reserved: \[([^\]]*)\] \| shared=(\d+)/(\d+)`)
)

func c8(ctx context.Context, e *env) (*result, error) {
	var l *live
	defer func() {
		if l != nil {
			l.close()
		}
	}()
	d := c8Details{}
	ok := true
	for i, profile := range []string{"exact", "exact-mock"} {
		var err error
		if i == 0 {
			if l, err = startLive(ctx, e, profile, nil, ""); err != nil {
				return nil, err
			}
		} else if err := l.restart(ctx, "python-"+profile, profile, nil); err != nil {
			return nil, err
		}
		name := map[bool]string{true: "python", false: "python-" + profile}[i == 0]
		p := &c8Profile{Profile: profile, Fields: map[string]any{}}
		if p.Config, err = refHelper(ctx, e, l, profile, nil, "c8_config.py"); err != nil {
			return nil, err
		}
		if err := c8CheckConfig(p); err != nil {
			return nil, err
		}
		bank := "/v1/default/banks/c8-" + profile
		if _, err := l.must2xx(ctx, http.MethodPut, bank, `{}`); err != nil {
			return nil, err
		}
		x, err := l.must2xx(ctx, http.MethodGet, bank+"/config", "")
		if err != nil {
			return nil, err
		}
		p.BankConfig = x.Body
		if err := c8CheckBank(p); err != nil {
			return nil, err
		}
		if err := c8Worker(p, filepath.Join(e.runDir, name+".log")); err != nil {
			return nil, err
		}
		ok = ok && len(p.Mismatches) == 0 && len(p.FieldIssues) == 0 && len(p.BankIssues) == 0 && p.WorkerOK
		d.Profiles = append(d.Profiles, p)
	}
	var parts []string
	for _, p := range d.Profiles {
		parts = append(parts, fmt.Sprintf("%s: %d vars resolved, %d mismatches, %d field issues, %d bank-config issues, worker ok %t",
			p.Profile, p.Checked, len(p.Mismatches), len(p.FieldIssues), len(p.BankIssues), p.WorkerOK))
	}
	return &result{Expected: ok, Summary: strings.Join(parts, "; "), Details: d}, nil
}

func c8CheckConfig(p *c8Profile) error {
	var c struct {
		Env []struct {
			Env   string  `json:"env"`
			Raw   string  `json:"raw"`
			Field *string `json:"field"`
			Value any     `json:"value"`
		} `json:"env"`
		Fields map[string]any `json:"fields"`
	}
	if err := json.Unmarshal(p.Config, &c); err != nil {
		return err
	}
	for _, r := range c.Env {
		if r.Field == nil {
			p.Unmapped = append(p.Unmapped, r.Env)
			continue
		}
		if r.Raw == "<set>" {
			continue
		}
		p.Checked++
		if !c8Same(r.Raw, r.Value) {
			p.Mismatches = append(p.Mismatches, c8Mismatch{Env: r.Env, Raw: r.Raw, Field: *r.Field, Value: r.Value})
		}
	}
	for f, want := range c8Fields {
		got := c.Fields[f]
		p.Fields[f] = got
		if !jsonEqual(got, want) {
			p.FieldIssues = append(p.FieldIssues, fmt.Sprintf("%s = %v, want %v", f, got, want))
		}
	}
	return nil
}

// c8Same: the resolved value equals the env string (numbers numerically, lists comma-joined).
func c8Same(raw string, v any) bool {
	switch t := v.(type) {
	case nil:
		return raw == ""
	case bool:
		b, err := strconv.ParseBool(raw)
		return err == nil && b == t
	case float64:
		f, err := strconv.ParseFloat(raw, 64)
		return err == nil && f == t
	case string:
		return t == raw
	case []any:
		parts := make([]string, len(t))
		for i, x := range t {
			parts[i] = fmt.Sprint(x)
		}
		return strings.Join(parts, ",") == raw
	}
	return false
}

func jsonEqual(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func c8CheckBank(p *c8Profile) error {
	var b struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(p.BankConfig, &b); err != nil {
		return err
	}
	for k, want := range c8Bank {
		if got := b.Config[k]; !jsonEqual(got, want) {
			p.BankIssues = append(p.BankIssues, fmt.Sprintf("%s = %v, want %v", k, got, want))
		}
	}
	return nil
}

func c8Worker(p *c8Profile, logPath string) error {
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var poll, stats []string
	for sc.Scan() && (poll == nil || stats == nil) {
		line := sc.Text()
		if m := c8PollRe.FindStringSubmatch(line); m != nil && poll == nil {
			poll, p.PollLoop = m, m[0]
		}
		if m := c8StatsRe.FindStringSubmatch(line); m != nil && stats == nil {
			stats, p.WorkerStats = m, m[0]
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	p.WorkerOK = poll != nil && stats != nil &&
		poll[1] == "1" && poll[2] == "none" && poll[3] == "1" &&
		stats[2] == "1" && stats[3] == "none" && stats[5] == "1"
	return nil
}
