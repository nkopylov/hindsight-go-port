package statickeys

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
)

// TestStaticKeysUpstream compares with the answers of Hindsight's extension (testdata/gen_static_keys.py).
func TestStaticKeysUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/static_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Keys  []*string `json:"keys"` // the UTF-8 bytes, one per code point
		Cases []struct {
			Config  map[string]string `json:"config"`
			Error   *string           `json:"error"`
			Tenants [][2]string       `json:"tenants"`
			Answers []any             `json:"answers"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Cases) < 30 {
		t.Fatalf("%d cases", len(golden.Cases))
	}
	for _, c := range golden.Cases {
		for _, ext := range []string{"static-keys", "hindsight_ext_static_keys_tenant:StaticKeysTenantExtension"} {
			env := []string{"HINDSIGHT_API_TENANT_EXTENSION=" + ext}
			for k, v := range c.Config {
				env = append(env, "HINDSIGHT_API_TENANT_"+strings.ToUpper(k)+"="+v)
			}
			a, err := apikey.FromEnv(env, "public")
			if c.Error != nil {
				if err == nil || err.Error() != "Failed to instantiate extension '"+ext[strings.Index(ext, ":")+1:]+"': "+*c.Error {
					t.Errorf("%q: %v\nwant %s", c.Config, err, *c.Error)
				}
				continue
			}
			if err != nil {
				t.Errorf("%q: %v", c.Config, err)
				continue
			}
			var tenants [][2]string
			for _, u := range a.Tenants() {
				tenants = append(tenants, [2]string{u.Schema, u.ID})
			}
			if got, want := toJSON(t, tenants), toJSON(t, c.Tenants); got != want && len(tenants)+len(c.Tenants) > 0 {
				t.Errorf("%q: tenants %s, want %s", c.Config, got, want)
			}
			for i, k := range golden.Keys {
				var got any
				if caller, err := a.Authenticate(context.Background(), fromLatin1(k)); err != nil {
					got = strings.TrimPrefix(err.Error(), "Authentication failed: ")
				} else {
					got = []string{caller.Schema, caller.TenantID, caller.KeyID}
				}
				want := c.Answers[i]
				if s, ok := want.(string); ok {
					want = strings.TrimPrefix(s, "Authentication failed: ")
				}
				if g, w := toJSON(t, got), toJSON(t, want); g != w {
					t.Errorf("%q key %d: %s, want %s", c.Config, i, g, w)
				}
			}
		}
	}
}

func fromLatin1(s *string) *string {
	if s == nil {
		return nil
	}
	b := []byte{}
	for _, r := range *s {
		b = append(b, byte(r))
	}
	out := string(b)
	return &out
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
