//go:build oracle

package banktemplate

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var junk = []string{`null`, `true`, `false`, `0`, `1`, `-1`, `1.5`, `2.0`, `"x"`, `""`, `"5"`, `" 7 "`, `"1_000"`, `[]`, `{}`,
	`["a"]`, `{"a": 1}`, `300`, `2147483648`, `123456789012345678901234567890`, `"true"`, `[["a"]]`}

var strPool = []string{"", " ", "\t\n", "abc", "Grüße — ok", "a/b", "x\u0007y", strings.Repeat("é", 100), strings.Repeat("a", 192),
	"0 * * * *", "*/5 * * * *", "not a cron", "concise", "custom", "verbose", "verbatim", "chunks", "bogus", "per_tag",
	"combined", "shared", "all", "exact", "any", "world", "experience", "observation", "full", "delta", "fixed",
	"adaptive", "Europe/Rome", "{x} {{y}}", "mm-1", "mm-2", "Rule A", "Rule B"}

var intPool = []string{`0`, `1`, `3`, `5`, `6`, `100`, `255`, `256`, `2048`, `8192`, `8193`, `-1`, `2147483647`, `2147483648`,
	`-2147483648`, `-2147483649`, `"512"`, `512.0`, `512.5`, `true`, `"1e3"`, `" 42 "`, `1e3`}

var floatPool = []string{`0.5`, `1`, `"0.3"`, `2.0`, `-1.5`, `true`, `0`, `"x"`, `1e-7`}

var boolPool = []string{`true`, `false`, `"true"`, `"no"`, `0`, `1`, `2`, `"yes"`, `"off"`, `1.0`}

var versionPool = []string{`"1"`, `"1"`, `"1"`, `"1"`, `"0"`, `"2"`, `"-1"`, `"abc"`, `""`, `" 1 "`, `"01"`, `"1.0"`, `"١"`,
	`"1_0"`, `"+1"`, `"-0"`, `1`, `null`, `"99999999999999999999999"`, `"1_"`, `"_1"`, `"0_1"`}

var dictKeys = []string{"a", "refresh_cron", "mode", "refresh_after_consolidation", "fact_types", "strict", "x"}

func lit(s string) any {
	v, err := pyjson.LoadsString(s)
	if err != nil {
		panic(err)
	}
	return v
}

func pick(r *rand.Rand, pool []string) any { return lit(pool[r.IntN(len(pool))]) }

type gen struct{ r *rand.Rand }

func (g gen) value(s *binding.Schema, depth int) any {
	r := g.r
	if s == nil || r.IntN(25) == 0 {
		return pick(r, junk)
	}
	switch s.Type {
	case "default", "definitions":
		return g.value(s.Schema, depth)
	case "nullable":
		if r.IntN(5) == 0 {
			return nil
		}
		return g.value(s.Schema, depth)
	case "definition-ref":
		return g.value(binding.Definition(s.SchemaRef), depth)
	case "function-after", "function-before", "function-wrap":
		return g.value(s.Schema, depth)
	case "str":
		return strPool[r.IntN(len(strPool))]
	case "int":
		return pick(r, intPool)
	case "float":
		return pick(r, floatPool)
	case "bool":
		return pick(r, boolPool)
	case "literal", "enum":
		vals := s.Expected
		if s.Type == "enum" {
			vals = s.Members
		}
		if len(vals) == 0 || r.IntN(6) == 0 {
			return strPool[r.IntN(len(strPool))]
		}
		return vals[r.IntN(len(vals))]
	case "list":
		if depth > 4 {
			return []any{}
		}
		n := r.IntN(4)
		out := make([]any, n)
		for i := range out {
			out[i] = g.value(s.ItemsSchema, depth+1)
		}
		return out
	case "dict":
		m := pyjson.NewOrderedMap()
		if depth > 4 {
			return m
		}
		for n := r.IntN(3); n > 0; n-- {
			if s.ValuesSchema != nil {
				m.Set(dictKeys[r.IntN(len(dictKeys))], g.value(s.ValuesSchema, depth+1))
			} else {
				m.Set(dictKeys[r.IntN(len(dictKeys))], pick(r, junk))
			}
		}
		return m
	case "union":
		if len(s.Choices) == 0 {
			return pick(r, junk)
		}
		return g.value(s.Choices[r.IntN(len(s.Choices))].Schema, depth)
	case "tagged-union":
		if len(s.Choices) == 0 {
			return pick(r, junk)
		}
		return g.value(s.Choices[r.IntN(len(s.Choices))].Schema, depth)
	case "model":
		return g.model(s.Schema, depth)
	case "model-fields":
		return g.model(s, depth)
	}
	return pick(r, junk)
}

func (g gen) model(s *binding.Schema, depth int) any {
	for s != nil && s.Type != "model-fields" {
		s = s.Schema
	}
	m := pyjson.NewOrderedMap()
	if s == nil || depth > 5 {
		return m
	}
	share := 2 + g.r.IntN(6)
	for _, f := range s.Fields {
		required := f.Schema != nil && f.Schema.Type != "default"
		if required && g.r.IntN(12) != 0 || !required && g.r.IntN(share) == 0 {
			m.Set(f.Name, g.value(f.Schema, depth+1))
		}
	}
	if g.r.IntN(15) == 0 {
		m.Set("zz_extra", pick(g.r, junk))
	}
	return m
}

func (g gen) manifest() string {
	r := g.r
	switch r.IntN(40) {
	case 0:
		return []string{"", "{", "[]", "null", `"x"`, "1", `{"version": 1e400}`, "{\"version\": \"1\",}", "\ufeff{}", "{} x"}[r.IntN(10)]
	case 1:
		return `{"version": "1", "bank": {"retain_chunk_size": ` + strings.Repeat("9", 4301) + `}}`
	}
	mm, _ := modelSchema("BankTemplateMentalModel")
	dir, _ := modelSchema("BankTemplateDirective")
	cfg, _ := modelSchema("BankTemplateConfig")
	m := pyjson.NewOrderedMap()
	if r.IntN(15) != 0 {
		m.Set("version", pick(r, versionPool))
	}
	if r.IntN(2) == 0 {
		b := g.value(cfg, 0)
		if bm, ok := b.(*pyjson.OrderedMap); ok && r.IntN(3) == 0 {
			bm.Set("retain_extraction_mode", []any{"custom", "concise", "bogus", nil}[r.IntN(4)])
			bm.Set("retain_custom_instructions", []any{"Only facts.", "", nil}[r.IntN(3)])
		}
		m.Set("bank", b)
	}
	items := func(s *binding.Schema, key string) any {
		if r.IntN(10) == 0 {
			return pick(r, junk)
		}
		n := r.IntN(4)
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			if i > 0 && r.IntN(6) == 0 {
				out = append(out, out[r.IntN(i)])
				continue
			}
			it := g.model(s, 1)
			if im, ok := it.(*pyjson.OrderedMap); ok && r.IntN(3) != 0 {
				im.Set(key, strPool[r.IntN(len(strPool))])
			}
			out = append(out, it)
		}
		return out
	}
	if r.IntN(2) == 0 {
		m.Set("mental_models", items(mm, "id"))
	}
	if r.IntN(2) == 0 {
		m.Set("directives", items(dir, "name"))
	}
	if r.IntN(20) == 0 {
		m.Set("zz_extra", 1)
	}
	s, err := pyjson.Dumps(m, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func jsonList(l []string) []any {
	if l == nil {
		return []any{}
	}
	return anyList(l)
}

// goAnswer is what banktemplate.parse answers, computed by the port.
func goAnswer(body string) json.RawMessage {
	m, err := ParseBody([]byte(body))
	out := pyjson.NewOrderedMap()
	var ve *engine.ErrValue
	if errors.As(err, &ve) {
		out.Set("detail", ve.Msg)
		return raw(out)
	}
	if err != nil {
		out.Set("go_error", err.Error())
		return raw(out)
	}
	man := pyjson.NewOrderedMap()
	man.Set("version", m.Version)
	if cu := m.ConfigUpdates(); cu != nil {
		man.Set("config_updates", cu)
	} else {
		man.Set("config_updates", nil)
	}
	if m.MentalModels == nil {
		man.Set("mental_models", nil)
	} else {
		l := []any{}
		for _, x := range m.MentalModels {
			e := pyjson.NewOrderedMap()
			e.Set("id", x.ID)
			e.Set("name", x.Name)
			e.Set("source_query", x.SourceQuery)
			e.Set("tags", jsonList(x.Tags))
			e.Set("max_tokens", x.MaxTokens)
			e.Set("trigger", x.TriggerDump)
			l = append(l, e)
		}
		man.Set("mental_models", l)
	}
	if m.Directives == nil {
		man.Set("directives", nil)
	} else {
		l := []any{}
		for _, d := range m.Directives {
			e := pyjson.NewOrderedMap()
			e.Set("name", d.Name)
			e.Set("content", d.Content)
			e.Set("priority", d.Priority)
			e.Set("is_active", d.IsActive)
			e.Set("tags", jsonList(d.Tags))
			l = append(l, e)
		}
		man.Set("directives", l)
	}
	man.Set("dry_run", DryRun("b", m).JSON())
	out.Set("manifest", man)
	return raw(out)
}

func answerKind(ans json.RawMessage) string {
	s := string(ans)
	switch {
	case strings.HasPrefix(s, `{"manifest"`):
		return "valid"
	case strings.HasPrefix(s, `{"detail": "Template schema validation failed`):
		return "schema"
	case strings.HasPrefix(s, `{"detail": "Template validation failed`):
		return "semantic"
	case strings.HasPrefix(s, `{"detail"`):
		return "json"
	}
	return "other"
}

func raw(v any) json.RawMessage {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return json.RawMessage(s)
}

// TestOracle compares the port with the reference on random manifests, broken ones included.
func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	t.Run("Validate", func(t *testing.T) {
		g := gen{oracletest.Rand(t)}
		cases := make([]oracletest.Case, oracletest.N())
		kinds := map[string]int{}
		for i := range cases {
			body := g.manifest()
			ans := goAnswer(body)
			kinds[answerKind(ans)]++
			cases[i] = oracletest.Case{Fn: "banktemplate.parse", Args: map[string]any{"body": body},
				Want: func() any { return ans }}
		}
		t.Logf("answers: %v", kinds)
		oracletest.Run(t, pool, cases)
	})
}
