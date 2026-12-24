package apikey

import (
	"context"
	"strings"
	"testing"
)

func keyRights(t *testing.T, keys string, more ...string) (Authenticator, error) {
	t.Helper()
	return FromEnv(append([]string{envExtension + "=" + KeyRightsExtension, "HINDSIGHT_API_TENANT_KEYS=" + keys}, more...), "public")
}

func TestKeyRights(t *testing.T) {
	a, err := keyRights(t, `[{"key":"admin"},{"key":"dan","read":["user:dan","kind:rule"],"write":["user:dan"]},{"key":"eve","read":["user:eve"],"write":[]}]`)
	if err != nil {
		t.Fatal(err)
	}
	for key, limited := range map[string]bool{"admin": false, "dan": true, "eve": true} {
		c, err := a.Authenticate(context.Background(), &key)
		if err != nil || (c.Rights != nil) != limited || c.Schema != "public" || c.KeyID == key {
			t.Errorf("%s: %+v, %v", key, c, err)
		}
	}
	bad := "Dan"
	for _, key := range []*string{nil, new(string), &bad} {
		if _, err := a.Authenticate(context.Background(), key); err == nil {
			t.Errorf("key %v got in", key)
		}
	}
}

func TestKeyRightsRefusesUnclearSettings(t *testing.T) {
	for _, keys := range []string{"", "[]", "{}", "null", `[{"key":"secret-1"}] x`, `[{"read":["a"],"write":["a"]}]`,
		`[{"key":"secret-1","raed":["a"]}]`, `[{"key":"secret-1","read":["a"]}]`, `[{"key":"secret-1","write":["a"]}]`,
		`[{"key":"secret-1","read":[],"write":[]}]`, `[{"key":"secret-1","read":[""],"write":[]}]`,
		`[{"key":"secret-1","read":null,"write":["a"]}]`, `[{"key":"secret-1"},{"key":"secret-1"}]`} {
		if _, err := keyRights(t, keys); err == nil || strings.Contains(err.Error(), "secret-1") {
			t.Errorf("%s: %v", keys, err)
		}
	}
	for _, more := range []string{"HINDSIGHT_API_MCP_AUTH_TOKEN=x", "HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED=true"} {
		if _, err := keyRights(t, `[{"key":"k"}]`, more); err == nil {
			t.Errorf("%s would let MCP clients past the rights", more)
		}
	}
}
