package handlers

import "testing"

func TestWithMCPSwitches(t *testing.T) {
	const notFound = `{"detail":"Not Found"}`
	for _, tc := range []struct {
		name, env, path string
		status          int
		body            string
	}{
		{"off in config", "HINDSIGHT_API_MCP_ENABLED=false", "/mcp/b/", 404, notFound},
		{"left to python", EnvServeMCP + "=false", "/mcp/b/", 501, `{"detail":"Not implemented yet"}`},
		{"left to python, no slash", EnvServeMCP + "=0", "/mcp", 501, `{"detail":"Not implemented yet"}`},
		{"other paths pass", EnvServeMCP + "=false", "/mcpx", 404, notFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, tc.env)
			h, err := s.WithMCP([]string{tc.env}, s.Handler())
			if err != nil {
				t.Fatal(err)
			}
			if a := do(t, h, "POST", tc.path, "{}", ""); a.status != tc.status || a.body != tc.body {
				t.Errorf("%d %s", a.status, a.body)
			}
		})
	}
	if _, err := newServer(t).WithMCP([]string{EnvServeMCP + "=maybe"}, nil); err == nil {
		t.Error("a non-boolean switch was accepted")
	}
}
