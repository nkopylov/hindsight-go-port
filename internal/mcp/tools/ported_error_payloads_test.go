package tools

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Ports of tests/test_mcp_error_payloads.py: a tool error is valid JSON whatever its message holds.

var hostileMessages = []string{
	`relation "memory_units" does not exist`,
	`column "tags" is of type text[] but expression is of type text`,
	`duplicate key value violates unique constraint "banks_pkey"`,
	`back\slash`,
	"line one\nline two",
	"tab\there and \"quotes\"",
	"unicode: — é 中文",
	"",
}

func TestPortedErrorPayloads(t *testing.T) {
	for _, msg := range hostileMessages {
		t.Run("test_error_payload_is_parseable_json/"+msg, func(t *testing.T) {
			for _, multi := range []bool{true, false} {
				e := mmFixture()
				e.results["delete_directive"] = errors.New(msg)
				eq(t, "result", parsed(t, runTool(t, e, multi, "delete_directive", `{"directive_id":"d"}`)), om("error", msg))
			}
		})
		t.Run("test_error_payload_keeps_its_empty_collection/"+msg, func(t *testing.T) {
			for _, multi := range []bool{true, false} {
				e := mmFixture()
				e.results["recall_async"] = errors.New(msg)
				eq(t, "result", parsed(t, runTool(t, e, multi, "recall", `{"query":"q"}`)), om("error", msg, "results", []any{}))
				e.results["list_directives"] = errors.New(msg)
				eq(t, "items", parsed(t, runTool(t, e, multi, "list_directives", `{}`)), om("error", msg, "items", []any{}))
			}
		})
	}
	t.Run("test_error_payload_accepts_a_plain_string", func(t *testing.T) {
		eq(t, "result", parsed(t, callAt(t, mmFixture(), true, "", "delete_directive", `{"directive_id":"d"}`)),
			om("error", "No bank_id configured"))
	})
	t.Run("test_no_tool_builds_error_json_by_interpolation", func(t *testing.T) {
		files, _ := filepath.Glob("*.go")
		re := regexp.MustCompile(`\{\\?"error\\?"`)
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for i, line := range strings.Split(string(b), "\n") {
				if re.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
					t.Errorf("%s:%d builds error JSON by hand: %s", f, i+1, strings.TrimSpace(line))
				}
			}
		}
	})
}
