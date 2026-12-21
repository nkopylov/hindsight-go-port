//go:build oracle && integration

package configresolver

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var profileVars = map[string]string{
	"HSRUN_PORT":            "18888",
	"HSRUN_DATABASE_URL":    "postgresql://hs:hs@127.0.0.1:15432/hindsight",
	"HSRUN_PROXY_URL":       "http://127.0.0.1:18999",
	"HSRUN_FLASHRANK_CACHE": "/tmp/flashrank",
}

// envs are the global configurations the cases run under: the phase-1 reference profile, and
// the same with env-level overrides of configurable fields (a strategy, tight retain budget).
func envs(t *testing.T) [][]string {
	t.Helper()
	p, err := proc.LoadProfile("../../harness/profiles", "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	base, err := p.Expand(profileVars)
	if err != nil {
		t.Fatal(err)
	}
	tight := append(append([]string(nil), base...),
		"HINDSIGHT_API_RETAIN_CHUNK_SIZE=1000",
		"HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS=1200",
		`HINDSIGHT_API_RETAIN_STRATEGIES={"deep": {"retain_chunk_size": 900}, "note": {"retain_mission": "notes"}}`,
		"HINDSIGHT_API_RECALL_BUDGET_MIN=20",
		"HINDSIGHT_API_RECALL_BUDGET_MAX=60",
		"HINDSIGHT_API_DEFAULT_TIMEZONE=Europe/Rome",
		"HINDSIGHT_API_OBSERVATIONS_MISSION=global mission",
	)
	return [][]string{base, tight}
}

type upCase struct {
	env            int
	stored         string // banks.config as inserted; "" for no row before the update
	updates        string
	defaultUpdates string // default bank template config updates; "" for none
}

type pyFlow struct {
	Payload    *string `json:"payload"`
	CrossField bool    `json:"cross_field"`
	OpError    []any   `json:"op_error"`
}

type pyResolved struct {
	Values    map[string][]string `json:"values"`
	Public    [][]string          `json:"public"`
	Overrides [][]string          `json:"overrides"`
	Batch     [][]string          `json:"batch"`
}

func TestOracleUpdates(t *testing.T) {
	o := seededPool(t)
	ctx := context.Background()
	db := openDB(t)

	envList := envs(t)
	var resolvers []*Resolver
	var envMaps []map[string]string
	for _, env := range envList {
		cfg, err := config.Load(env)
		if err != nil {
			t.Fatal(err)
		}
		resolvers = append(resolvers, New(cfg, db, fq.Names{Configured: testSchema}))
		m := map[string]string{}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
		envMaps = append(envMaps, m)
	}

	rnd := oracletest.Rand(t)
	cases := generateCases(rnd, len(envList))
	covered := map[string]bool{}
	outcomes := map[string]int{}
	bad := 0
	for i, c := range cases {
		for k := range mustLoads(c.updates).(*pyjson.OrderedMap).All() {
			covered[normalizeKey(k)] = true
		}
		diffs := runCase(t, ctx, o, db, resolvers[c.env], envMaps[c.env], i, c, outcomes)
		if len(diffs) > 0 {
			bad++
			if bad <= 25 {
				t.Errorf("case %d env %d stored %s exists=%v default=%s updates %s:\n  %s", i, c.env, c.stored, c.stored != "", c.defaultUpdates, c.updates, strings.Join(diffs, "\n  "))
			}
		}
	}
	for _, f := range fieldTypes {
		if !covered[f.name] {
			t.Errorf("no case updates %s", f.name)
		}
	}
	t.Logf("updates: %d cases (%v), %d with differences", len(cases), outcomes, bad)
}

func runCase(t *testing.T, ctx context.Context, o *oracle.Pool, db *pool.Pool, r *Resolver, env map[string]string, i int, c upCase, outcomes map[string]int) []string {
	pyBank, goBank := fmt.Sprintf("py-%d", i), fmt.Sprintf("go-%d", i)
	exists := c.stored != ""
	if exists {
		insertBank(t, db, pyBank, c.stored)
		insertBank(t, db, goBank, c.stored)
	}
	stored := storedText(t, db, pyBank)
	args := map[string]any{"env": env, "bank_id": pyBank, "updates": c.updates, "stored": stored, "bank_exists": exists}
	if c.defaultUpdates != "" {
		args["default_updates"] = c.defaultUpdates
		r.DefaultTemplateUpdates = func() *pyjson.OrderedMap { return mustLoads(c.defaultUpdates).(*pyjson.OrderedMap) }
	} else {
		r.DefaultTemplateUpdates = nil
	}
	if !exists {
		args["persist_stored"] = "{}"
	} else {
		args["persist_stored"] = *stored
	}

	var diffs []string
	var py pyFlow
	pyErr := o.CallInto(ctx, "config.update_flow", args, &py)
	if pyErr == nil && py.OpError != nil {
		pyErr = &OperationError{Status: int(py.OpError[0].(float64)), Reason: py.OpError[1].(string)}
	}
	v, goErr := r.ValidateForBank(ctx, goBank, mustLoads(c.updates).(*pyjson.OrderedMap), exists)
	var goPayload string
	if goErr == nil {
		if !exists {
			insertBank(t, db, goBank, "{}")
		}
		goPayload = pyval.Dumps(v.Updates, true)
		goErr = r.Persist(ctx, goBank, v)
	}
	if pe, ge := errText(pyErr), errText(goErr); pe != ge && (!isSortTypeError(pe) || !isSortTypeError(ge)) {
		diffs = append(diffs, "outcome:\n    py "+pe+"\n    go "+ge)
		return diffs
	}
	outcome := "rejected"
	if pyErr == nil {
		outcome = "accepted"
		if !exists {
			insertBank(t, db, pyBank, "{}")
		}
		if *py.Payload != goPayload {
			diffs = append(diffs, "payload:\n    py "+*py.Payload+"\n    go "+goPayload)
		}
		if py.CrossField != (v.parent != nil) {
			diffs = append(diffs, fmt.Sprintf("cross-field check: py %v go %v", py.CrossField, v.parent != nil))
		}
		exec(t, db, `UPDATE `+fq.Quote(testSchema)+`.banks SET config = COALESCE(config, '{}'::jsonb) || $1::jsonb, updated_at = now() WHERE bank_id = $2`, *py.Payload, pyBank)
		if ps, gs := storedText(t, db, pyBank), storedText(t, db, goBank); *ps != *gs {
			diffs = append(diffs, "stored:\n    py "+*ps+"\n    go "+*gs)
		}
	} else if strings.HasPrefix(errText(pyErr), "OperationError") {
		outcome = "rejected-422"
	}
	outcomes[outcome]++
	if exists || pyErr == nil {
		diffs = append(diffs, compareResolved(t, ctx, o, r, env, pyBank, goBank)...)
	}
	return diffs
}

func compareResolved(t *testing.T, ctx context.Context, o *oracle.Pool, r *Resolver, env map[string]string, pyBank, goBank string) []string {
	var py pyResolved
	pyErr := o.CallInto(ctx, "config.resolve", map[string]any{"env": env, "bank_id": pyBank, "stored": storedText(t, r.db, pyBank)}, &py)
	res, goErr := r.Resolve(ctx, goBank, false)
	if pe, ge := errText(pyErr), errText(goErr); pe != ge {
		return []string{"resolve:\n    py " + pe + "\n    go " + ge}
	}
	if pyErr != nil {
		return nil
	}
	var diffs []string
	for _, f := range fieldTypes {
		want := py.Values[f.name]
		got := dumped(res.Get(f.name))
		if want[0] != got[0] || want[1] != got[1] {
			diffs = append(diffs, fmt.Sprintf("resolved %s: py %v go %v", f.name, want, got))
		}
	}
	public, _ := r.BankConfig(ctx, goBank, false)
	if d := compareItems("public", py.Public, public); d != "" {
		diffs = append(diffs, d)
	}
	overrides, _ := r.LoadOverrides(ctx, goBank, false)
	if d := compareItems("overrides", py.Overrides, overrides); d != "" {
		diffs = append(diffs, d)
	}
	batch, err := r.BankConfigs(ctx, []string{goBank})
	if err != nil {
		diffs = append(diffs, "batch: "+err.Error())
	} else if d := compareItems("batch", py.Batch, batch[goBank]); d != "" {
		diffs = append(diffs, d)
	}
	return diffs
}

// TestOracleBatch runs get_bank_configs over several rows at once, so a row that fails to parse
// ends the bulk load with the rows read before it kept.
func TestOracleBatch(t *testing.T) {
	o := seededPool(t)
	ctx := context.Background()
	db := openDB(t)
	envList := envs(t)
	cfg, err := config.Load(envList[1])
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, db, fq.Names{Configured: testSchema})
	env := map[string]string{}
	for _, kv := range envList[1] {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	rnd := oracletest.Rand(t)
	bad, partial := 0, 0
	for i := range 200 {
		var ids []string
		for j := range 1 + rnd.IntN(6) {
			id := fmt.Sprintf("batch-%d-%d", i, j)
			ids = append(ids, id)
			if rnd.IntN(6) != 0 {
				insertBank(t, db, id, storedPool[rnd.IntN(len(storedPool))])
			}
		}
		rows := bulkRows(t, db, ids)
		for _, row := range rows {
			if row[1] != nil && !strings.HasPrefix(*row[1].(*string), "{") {
				partial++
				break
			}
		}
		var py map[string][][]string
		if err := o.CallInto(ctx, "config.batch", map[string]any{"env": env, "bank_ids": ids, "rows": rows}, &py); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		got, err := r.BankConfigs(ctx, ids)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		for _, id := range ids {
			if d := compareItems(id, py[id], got[id]); d != "" {
				bad++
				if bad <= 10 {
					rj, _ := json.Marshal(rows)
					t.Errorf("case %d rows %s: %s", i, rj, d)
				}
			}
		}
	}
	t.Logf("batch: 200 cases (%d with a non-object row), %d differences", partial, bad)
}

// bulkRows is what the bulk query returns for ids, in its order: [bank_id, config text or nil].
func bulkRows(t *testing.T, db *pool.Pool, ids []string) [][]any {
	t.Helper()
	c, err := db.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	rs, err := c.Query(context.Background(), `
                    SELECT bank_id, config FROM `+fq.Quote(testSchema)+`.banks WHERE bank_id = ANY($1)
                    `, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	out := [][]any{}
	for rs.Next() {
		var id string
		var raw []byte
		if err := rs.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		row := []any{id, nil}
		if raw != nil {
			s := string(raw)
			row[1] = &s
		}
		out = append(out, row)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func dumped(v any) []string { return []string{pyval.TypeName(v), pyval.Dumps(v, false)} }

func compareItems(what string, py [][]string, m *pyjson.OrderedMap) string {
	got := [][]string{}
	for k, v := range m.All() {
		got = append(got, append([]string{k}, dumped(v)...))
	}
	pj, _ := json.Marshal(py)
	gj, _ := json.Marshal(got)
	if string(pj) != string(gj) {
		return what + ":\n    py " + string(pj) + "\n    go " + string(gj)
	}
	return ""
}

// ---- case generator ----

func obj(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func list(v ...any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func bigInt(s string) *big.Int { n, _ := new(big.Int).SetString(s, 10); return n }

func pick(rnd *rand.Rand, vals ...any) any { return vals[rnd.IntN(len(vals))] }

var junk = []any{nil, true, false, int64(0), int64(1), int64(-3), int64(7), float64(2.5), float64(3), "x", "", "5",
	list(), list("a"), list(int64(1)), obj(), obj("a", int64(1)), bigInt("100000000000000000000")}

func genByType(rnd *rand.Rand, types []string) any {
	if rnd.IntN(3) == 0 {
		return junk[rnd.IntN(len(junk))]
	}
	switch types[rnd.IntN(len(types))] {
	case "int":
		return pick(rnd, int64(1), int64(5), int64(100), int64(3000), int64(0), int64(-1), bigInt("99999999999999999999"))
	case "float":
		return pick(rnd, 0.5, 2.0, int64(3), 0.0, -1.5, 1e-9)
	case "bool":
		return pick(rnd, true, false)
	case "str":
		return pick(rnd, "hello", "", "Bank mission: remember everything ✓", "  ", "Ünïcødé {x}")
	case "list":
		return pick(rnd, list(), list("a", "b"), list(int64(1), "z"))
	case "dict":
		return pick(rnd, obj(), obj("k", int64(1)))
	}
	return nil
}

var labelGroups = []any{
	obj("key", "pedagogy", "values", list(obj("value", "scaffolding"))),
	obj("key", "topic", "free_values", true),
	obj("key", "pref", "multi_value", int64(1), "description", "d"),
	obj("type", "value"),
	obj("key", int64(1), "optional", "maybe", "tag", int64(2)),
	obj("key", "m", "type", "map", "fields", obj("a", obj("type", "bad", "fields", obj("b", obj("values", list(int64(1))))))),
	obj("key", strings.Repeat("k", 60), "values", list(obj("value", strings.Repeat("é", 40)))),
	"abc", int64(5), list(),
}

var triggers = []any{
	obj(), obj("mode", "delta"), obj("budget", "x", "mode", int64(3)), obj("refresh_cron", "0 3 * * *"),
	obj("refresh_cron", "bad"), obj("refresh_cron", "  "), obj("refresh_cron", "0 3 * * *", "refresh_after_consolidation", true),
	obj("refresh_cron", "*/15 * * * mon-fri", "full_refresh_cron", "0 3 * * 0"), obj("full_refresh_cron", "61 * * * *"),
	obj("min_refresh_interval_seconds", int64(-1), "fact_types", list("x"), "tags_match", "z", "exclude_mental_model_ids", list(int64(1))),
	obj("fact_types", list()), obj("fact_types", list("world", "observation")), obj("unknown", int64(1)),
	obj("tag_groups", list(obj("tags", list("a")), obj("and", list(obj("tags", list("b")), obj("not", obj("tags", list("c"))))))),
	obj("tag_groups", list(obj("and", list(obj("tags", list("x"), "resolve", "fuzzy"))))),
	obj("tag_groups", list(obj("tags", "a"), obj("or", int64(1)), obj("not", obj()), int64(5))),
	obj("response_schema", obj("type", "array")), obj("response_schema", obj("properties", obj("a", obj("type", "string")), "required", list("a", "b"))),
	obj("response_schema", obj("properties", obj("a", obj("type", "date")))), obj("response_schema", obj("properties", obj("a", int64(1)))),
	obj("response_schema", obj("properties", obj("a", obj("type", list("string"))))), obj("response_schema", "x"),
	obj("recall_max_tokens", "5", "include_chunks", "yes", "keep_trace", int64(1), "reflect_search_observations_max_tokens", int64(0)),
	obj("budget", "high", "recall_chunks_max_tokens", 2.5, "reflect_search_observations_include_entities", "maybe"),
}

var defaultOptions = []any{
	obj(), obj("reflect_search_observations_max_tokens", int64(10)), obj("reflect_search_observations_max_tokens", int64(0)),
	obj("reflect_search_observations_include_entities", "maybe", "reflect_search_mental_models_max_tokens", 1.5),
	obj("reflect_search_observations_max_tokens", "5", "reflect_search_mental_models_max_tokens", 2.0), obj("bogus", int64(1), "abc", true),
	obj("reflect_search_mental_models_max_tokens", "1e3"), obj("reflect_search_observations_max_tokens", true),
}

var consolidationStrategies = []any{
	list(), list(obj("scopes", list(obj("tags", list("a:*"))), "observations_mission", "m")), list(obj("scope", int64(1))), list(int64(5)),
	list(obj("scopes", list(obj("tags", "a", "tags_match", "x"), int64(5)))), list(obj(), obj("max_observations_per_scope", "x")),
	list(obj("scopes", list(obj("tags", list("a"), "tags_match", "exact", "extra", int64(1))))), "x",
}

var retainStrategies = []any{
	obj(), obj("fast", obj("retain_chunk_size", int64(500))), obj("", obj()), obj("  ", obj("retain_chunk_size", int64(1))),
	obj("x", int64(5)), obj("x", obj("retain_chunk_size", "a")), obj("x", obj("default_observation_scopes", "bad")),
	obj("x", obj("retain_chunk_size", int64(100000))), obj("x", obj("HINDSIGHT_API_RETAIN_CHUNK_SIZE", int64(0))),
	obj("x", obj("retain_chunk_size", int64(0))), obj("x", obj("retain_chunk_size", nil)), obj("x", obj("retain_max_attachments_per_chunk", int64(0))),
	obj("ok", obj("retain_mission", "m"), "big", obj("retain_chunk_size", int64(5000), "retain_structured_chunk_size", int64(-1))),
	obj("x", obj("default_observation_scopes", list(list("a"))), "y", obj("observations_mission", obj("a", int64(1)))),
}

var policies = []any{
	obj("enabled", true, "rules", list(obj("on", "sensitive_data", "action", "redact"))),
	obj("rules", list(obj("on", "sensitive_data", "action", "block", "exclude", list("credit_card", "nope", "abc")))),
	obj("rules", list(obj("on", "x", "action", "nope"))), obj("rules", list(obj("on", ""))), obj("rules", "ab"),
	obj("rules", int64(5)), "x", list(), obj(), obj("rules", list(obj("on", "x", "action", list("a")))),
}

// domainValues are values that exercise the field-specific checks.
func domainValue(rnd *rand.Rand, field string) (any, bool) {
	switch field {
	case "default_timezone":
		return pick(rnd, "Europe/Rome", "UTC", "Mars/Olympus", "europe/rome", "../etc/passwd", "Europe//Rome", "", "zone.tab", "Etc/GMT+5", "Local"), true
	case "recall_budget_function":
		return pick(rnd, "fixed", "ADAPTIVE", "x", nil, int64(3)), true
	case "disposition_skepticism", "disposition_literalism", "disposition_empathy":
		return pick(rnd, int64(1), int64(5), int64(0), int64(6), 3.0, true, nil), true
	case "mcp_server_instructions":
		return pick(rnd, strings.Repeat("a", 4000), strings.Repeat("я", 4001), "short"), true
	case "reflect_kb_search_media_types":
		return pick(rnd, list("image"), list("image", "bogus"), list("zzz", "aaa", "zzz"), list(int64(3), int64(1)), list(list(int64(1))), list(nil), list()), true
	case "entity_labels":
		g := labelGroups[rnd.IntN(len(labelGroups))]
		return pick(rnd, list(g), list(labelGroups[0], g), obj("attributes", list(g)), obj("attributes", int64(5)), obj("attributes", "ab"), obj("attributes", list()), list()), true
	case "page_default_trigger":
		return triggers[rnd.IntN(len(triggers))], true
	case "reflect_default_options":
		return defaultOptions[rnd.IntN(len(defaultOptions))], true
	case "consolidation_strategies":
		return consolidationStrategies[rnd.IntN(len(consolidationStrategies))], true
	case "retain_strategies":
		return retainStrategies[rnd.IntN(len(retainStrategies))], true
	case "default_observation_scopes":
		return pick(rnd, "combined", "bogus", list(list("a")), list(list("a", int64(1))), list("a"), int64(5)), true
	case "memory_defense":
		return policies[rnd.IntN(len(policies))], true
	case "recall_budget_fixed_low", "recall_budget_fixed_mid", "recall_budget_fixed_high", "recall_budget_min", "recall_budget_max":
		return pick(rnd, int64(1), int64(10), int64(500), int64(0), int64(-2), nil, true, 2.0), true
	case "session_retention_days":
		return pick(rnd, int64(0), int64(45), int64(-1), nil, true, 2.0, "7"), true
	case "recall_budget_adaptive_low", "recall_budget_adaptive_mid", "recall_budget_adaptive_high":
		return pick(rnd, 0.5, int64(2), 0.0, int64(-1), nil, true, "1"), true
	case "retain_chunk_size", "retain_structured_chunk_size", "retain_max_attachments_per_chunk":
		return pick(rnd, int64(0), int64(1), int64(800), int64(1100), int64(100000), nil, int64(-5)), true
	}
	return nil, false
}

func keyName(rnd *rand.Rand, field string) string {
	switch rnd.IntN(10) {
	case 0:
		return "HINDSIGHT_API_" + strings.ToUpper(field)
	case 1:
		return strings.ToUpper(field[:1]) + field[1:]
	}
	if field == "page_default_trigger" && rnd.IntN(4) == 0 {
		return "knowledge_page_default_trigger"
	}
	return field
}

func fieldValue(rnd *rand.Rand, field string) any {
	if rnd.IntN(2) == 0 {
		if v, ok := domainValue(rnd, field); ok {
			return v
		}
	}
	return genByType(rnd, typesOf[field])
}

var storedPool = []string{
	`{}`, `{}`, `{}`,
	`{"recall_budget_max": 10}`, `{"recall_budget_min": 50, "recall_budget_max": 80}`,
	`{"retain_chunk_size": 2000, "observations_mission": {"a": 1}}`, `{"retain_chunk_size": "abc", "enable_observations": "yes"}`,
	`{"HINDSIGHT_API_RECALL_BUDGET_MIN": 30, "default_observation_scopes": 5}`,
	`{"retain_strategies": {"s": {"retain_chunk_size": "x", "observations_mission": [1], "HINDSIGHT_API_X": 1}, "t": 3}}`,
	`{"recall_budget_min": null, "retain_mission": null, "unknown_key": 1, "llm_api_key": "secret"}`,
	`{"knowledge_page_default_trigger": {"mode": "delta"}}`, `{"retain_max_attachments_per_chunk": 0}`,
	`{"retain_strategies": {"wide": {"retain_chunk_size": 1500}}}`, `{"recall_budget_adaptive_low": 1, "disposition_empathy": 4.0}`,
	`{"entity_labels": {"attributes": []}, "mcp_enabled_tools": "recall", "reflect_mission": ["a", "b"]}`,
	`{"retain_chunk_size": 1100}`,
	`[1]`, `[]`, `null`, `"x"`, `0`,
}

var defaultTemplates = []string{`{"retain_chunk_size": 1500}`, `{"recall_budget_max": 5}`, `{"retain_mission": "tmpl", "recall_budget_min": null}`, `{}`}

func generateCases(rnd *rand.Rand, nEnv int) []upCase {
	var cases []upCase
	add := func(updates *pyjson.OrderedMap) {
		c := upCase{env: rnd.IntN(nEnv), stored: storedPool[rnd.IntN(len(storedPool))], updates: pyval.Dumps(updates, rnd.IntN(2) == 0)}
		if rnd.IntN(8) == 0 {
			c.stored = ""
			if rnd.IntN(2) == 0 {
				c.defaultUpdates = defaultTemplates[rnd.IntN(len(defaultTemplates))]
			}
		}
		cases = append(cases, c)
	}
	for _, f := range fieldTypes {
		for range 5 {
			add(obj(keyName(rnd, f.name), fieldValue(rnd, f.name)))
		}
		add(obj(f.name, nil))
	}
	var static []string
	for f := range allFields {
		if !configurable[f] && !credential[f] {
			static = append(static, f)
		}
	}
	slices.Sort(static)
	for range 25 {
		add(obj(keyName(rnd, config.CredentialFields[rnd.IntN(len(config.CredentialFields))]), "x"))
		add(obj(keyName(rnd, static[rnd.IntN(len(static))]), int64(1), "retain_mission", "m"))
	}
	for range 15 {
		add(obj(keyName(rnd, "memory_defense"), policies[rnd.IntN(len(policies))], "retain_mission", "m"))
	}
	add(obj("memory_defense", obj("enabled", true, "rules", list(obj("on", "sensitive_data", "action", "redact", "exclude", list("not_a_label"))))))
	add(obj("HINDSIGHT_API_MEMORY_DEFENSE", obj("rules", list(obj("on", "sensitive_data", "action", "redact", "exclude", list("not_a_label"))))))
	for _, k := range []string{"foo_bar", "HINDSIGHT_API_NOPE", "retain_chunk", "", "LLM_MODEL"} {
		add(obj(k, int64(1)))
	}
	for range 60 {
		m := pyjson.NewOrderedMap()
		for range 2 + rnd.IntN(3) {
			f := fieldTypes[rnd.IntN(len(fieldTypes))].name
			m.Set(keyName(rnd, f), fieldValue(rnd, f))
		}
		add(m)
	}
	for range 20 {
		add(obj("recall_budget_min", pick(rnd, int64(5), int64(70), int64(100)), "recall_budget_max", pick(rnd, nil, int64(60), int64(90))))
		add(obj(pick(rnd, "recall_budget_min", "recall_budget_max").(string), pick(rnd, int64(15), int64(40), int64(90))))
	}
	return cases
}

// isSortTypeError is the TypeError of sorting unknown media types of mixed kinds, whose operand
// types follow set iteration order (DV-30).
func isSortTypeError(s string) bool {
	return strings.HasPrefix(s, "TypeError: '<' not supported between instances of ")
}
