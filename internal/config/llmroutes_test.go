package config

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

const routing = "HINDSIGHT_API_LLM_REQUEST_EXTENSION=hindsight_ext_bank_llm_routing:BankLLMRoutingExtension"

// TestBankRoutesUpstream compares with the answers of Hindsight's extension (testdata/gen_bank_routes.py).
func TestBankRoutesUpstream(t *testing.T) {
	type answer struct {
		Refused string      `json:"refused"`
		LLM     []*string   `json:"llm"`
		APIKey  *string     `json:"api_key"`
		Headers [][2]string `json:"headers"`
	}
	var golden struct {
		Targets [][5]*string `json:"targets"`
		Cases   []struct {
			Config  map[string]string `json:"config"`
			Error   string            `json:"error"`
			Answers []*answer         `json:"answers"`
		} `json:"cases"`
	}
	b, err := os.ReadFile("testdata/bank_routes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	for _, c := range golden.Cases {
		environ := []string{routing}
		for k, v := range c.Config {
			environ = append(environ, "HINDSIGHT_API_LLM_REQUEST_"+strings.ToUpper(k)+"="+v)
		}
		r, err := parseBankRoutes(environ)
		if c.Error != "" {
			want := "Failed to instantiate extension 'BankLLMRoutingExtension': " + c.Error
			if err == nil || err.Error() != want {
				t.Errorf("%v: error %v, want %s", c.Config, err, want)
			}
			if err != nil && strings.Contains(err.Error(), "sk-leak") {
				t.Errorf("a key is in the error: %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", c.Config, err)
			continue
		}
		for i, tg := range golden.Targets {
			got, err := r.Match(LLMTarget{Schema: *tg[0], Bank: tg[1], Operation: tg[2], Provider: *tg[3], Model: *tg[4]})
			var a *answer
			switch {
			case err != nil:
				a = &answer{Refused: err.Error()}
			case got != nil:
				a = &answer{APIKey: got.APIKey, Headers: append([][2]string{}, got.Headers...)}
				if m := got.LLM; m != nil {
					a.LLM = []*string{&m.Provider, &m.Model, m.BaseURL, m.APIKey}
				}
			}
			if !reflect.DeepEqual(a, c.Answers[i]) {
				x, _ := json.Marshal(a)
				y, _ := json.Marshal(c.Answers[i])
				t.Errorf("%v, target %d: %s, want %s", c.Config, i, x, y)
			}
		}
	}
}

func TestExtensionsBuiltIn(t *testing.T) {
	base := []string{"HINDSIGHT_API_LLM_API_KEY=k"}
	routes := `HINDSIGHT_API_LLM_REQUEST_ROUTES=[{"bank":"*","api_key":"sk"}]`
	for _, tc := range []struct {
		env  []string
		want string
	}{
		{[]string{routing, routes}, ""},
		{[]string{routes}, ""},
		{[]string{routing}, "HINDSIGHT_API_LLM_REQUEST_ROUTES is required"},
		{[]string{routing, routes, "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true"}, "not compatible with HINDSIGHT_API_RETAIN_BATCH_ENABLED"},
		{[]string{"HINDSIGHT_API_LLM_REQUEST_EXTENSION=my.keys:Keys"}, "only hindsight_ext_bank_llm_routing:BankLLMRoutingExtension"},
		{[]string{"HINDSIGHT_API_MEMORY_DEFENSE_EXTENSION=hindsight_api.extensions.builtin.memory_defense_regex:MemoryDefenseRegexExtension"}, ""},
		{[]string{"HINDSIGHT_API_HTTP_EXTENSION=my.http:Routes"}, "no plugin of that name is compiled in"},
	} {
		c, err := Load(append(tc.env, base...))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%v: %v", tc.env, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%v: error %v, want %q", tc.env, err, tc.want)
		case err == nil && (c.Routes != nil) != (tc.env[0] == routing):
			t.Errorf("%v: routes %v", tc.env, c.Routes)
		}
	}
}
