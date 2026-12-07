package replay

import (
	"strings"
	"testing"
)

const (
	u1 = "3f2b8c1e-0a4d-4e7b-9c1f-2d3e4f5a6b7c"
	u2 = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d"
	v1 = "11111111-2222-4333-8444-555555555555"
	v2 = "66666666-7777-4888-9999-aaaaaaaaaaaa"
)

func chatBody(user string, extra string) []byte {
	return []byte(`{"model":"openai/gpt-6-luna","messages":[{"role":"system","content":"You extract facts."},` +
		`{"role":"user","content":` + quote(user) + `}],"max_completion_tokens":16000,"temperature":1` + extra + `}`)
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

func mustKey(t *testing.T, body []byte) *ChatKey {
	t.Helper()
	ck, err := CanonicalChat(body)
	if err != nil {
		t.Fatal(err)
	}
	return ck
}

func TestKeySameUUIDPatternSameKey(t *testing.T) {
	a := mustKey(t, chatBody("memories: "+u1+", "+u2+"; again "+u1, ""))
	b := mustKey(t, chatBody("memories: "+v1+", "+v2+"; again "+v1, ""))
	if a.Key != b.Key {
		t.Fatalf("same equality pattern gave different keys:\n%s\n%s", a.KeyObj, b.KeyObj)
	}
	if !strings.Contains(string(a.KeyObj), "⟨U1⟩, ⟨U2⟩; again ⟨U1⟩") {
		t.Fatalf("labels missing: %s", a.KeyObj)
	}
}

func TestKeyDifferentUUIDPatternDifferentKey(t *testing.T) {
	a := mustKey(t, chatBody("memories: "+u1+", "+u2+"; again "+u1, ""))
	b := mustKey(t, chatBody("memories: "+u1+", "+u2+"; again "+u2, ""))
	if a.Key == b.Key {
		t.Fatal("different equality pattern gave the same key")
	}
}

func TestKeyUUIDCaseInsensitiveLabel(t *testing.T) {
	a := mustKey(t, chatBody(u1+" "+strings.ToUpper(u1), ""))
	if a.Labels.Len() != 1 || !strings.Contains(string(a.KeyObj), "⟨U1⟩ ⟨U1⟩") {
		t.Fatalf("case variants should share a label: %s", a.KeyObj)
	}
}

func TestKeyLabelOrderFollowsJCS(t *testing.T) {
	// Member order in the request bytes must not change label numbering.
	a := mustKey(t, []byte(`{"messages":[{"content":"`+u1+`","role":"user"}],"model":"`+u2+`"}`))
	b := mustKey(t, []byte(`{"model":"`+v2+`","messages":[{"role":"user","content":"`+v1+`"}]}`))
	if a.Key != b.Key {
		t.Fatalf("%s\n%s", a.KeyObj, b.KeyObj)
	}
}

func TestKeyNumbersIntegerEqualsFloat(t *testing.T) {
	a := mustKey(t, chatBody("x", `,"seed":1`))
	b := mustKey(t, chatBody("x", `,"seed":1.0`))
	if a.Key != b.Key {
		t.Fatal("1 and 1.0 gave different keys")
	}
}

func TestKeyPromptTextExact(t *testing.T) {
	pairs := [][2]string{
		{`{"a": 1, "b": 2}`, `{"a":1,"b":2}`},
		{"x, y", "x,y"},
		{"line\n", "line"},
		{"Ü", "Ü"},
	}
	for _, p := range pairs {
		if mustKey(t, chatBody(p[0], "")).Key == mustKey(t, chatBody(p[1], "")).Key {
			t.Errorf("%q and %q gave the same key", p[0], p[1])
		}
	}
}

func TestKeyIgnoresExcludedFieldsAndFormatting(t *testing.T) {
	base := mustKey(t, chatBody("x", ""))
	with := mustKey(t, chatBody("x", `,"prompt_cache_key":"pk-1","stream_options":{"include_usage":true},"metadata":{"run":"7"}`))
	if base.Key != with.Key {
		t.Fatal("excluded top-level fields changed the key")
	}
	spaced := []byte(strings.ReplaceAll(string(chatBody("x", "")), `":`, `" : `))
	escaped := []byte(strings.Replace(string(chatBody("x", "")), `"model"`, `"\u006dodel"`, 1))
	if mustKey(t, spaced).Key != base.Key || mustKey(t, escaped).Key != base.Key {
		t.Fatal("JSON formatting changed the key")
	}
	nested := mustKey(t, chatBody("x", `,"response_format":{"metadata":1}`))
	if nested.Key == base.Key {
		t.Fatal("only top-level fields are excluded")
	}
}

func TestLabelHexIDs(t *testing.T) {
	mm := "mm-0123456789abcdef0123456789abcdef"
	kp := "kp-ffffffffffffffffffffffffffffffff"
	a := mustKey(t, chatBody(mm+" "+kp+" "+u1+" "+mm+" xmm-0123456789abcdef0123456789abcdef", ""))
	want := "⟨mm-1⟩ ⟨kp-1⟩ ⟨U1⟩ ⟨mm-1⟩ xmm-0123456789abcdef0123456789abcdef"
	if !strings.Contains(string(a.KeyObj), want) {
		t.Fatalf("got %s", a.KeyObj)
	}
}

func TestLabelResponseRoundTrip(t *testing.T) {
	const ghost = "99999999-9999-4999-8999-999999999999"
	rec := mustKey(t, chatBody("pick from "+u1+" and "+u2, ""))
	resp := []byte(`{"choices":[{"message":{"content":"{\"ids\": [\"` + u2 + `\", \"` + strings.ToUpper(u1) + `\", \"` + ghost + `\"]}"}}]}`)
	labelled, hallucinated := LabelResponse(resp, rec.Labels)
	if strings.Contains(string(labelled), u2) || !strings.Contains(string(labelled), `⟨U2⟩\", \"⟨U1⟩`) {
		t.Fatalf("labelled: %s", labelled)
	}
	if len(hallucinated) != 1 || hallucinated[0] != ghost {
		t.Fatalf("hallucinated = %v", hallucinated)
	}
	cur := mustKey(t, chatBody("pick from "+v1+" and "+v2, ""))
	if cur.Key != rec.Key {
		t.Fatal("keys differ")
	}
	out, unknown := UnlabelResponse(labelled, cur.Labels)
	want := strings.NewReplacer(u2, v2, strings.ToUpper(u1), v1).Replace(string(resp))
	if string(out) != want || len(unknown) != 0 {
		t.Fatalf("unlabelled %s (unknown %v), want %s", out, unknown, want)
	}
	if _, unknown := UnlabelResponse([]byte(`"⟨U9⟩"`), cur.Labels); len(unknown) != 1 {
		t.Fatal("undefined label not reported")
	}
}
