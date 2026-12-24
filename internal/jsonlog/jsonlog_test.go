package jsonlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

const text = "héllo \"x\"\n\t日本 😀 </a> \x7f"

func TestLine(t *testing.T) {
	var out bytes.Buffer
	l := slog.New(New(&out, slog.LevelInfo, nil))
	l.Debug("hidden")
	l.With("a", 1).WithGroup("g").WarnContext(fq.WithSchema(t.Context(), "acme"), text, "error", errors.New("boom"))
	want := `^\{"severity": "WARNING", "message": "h\\u00e9llo \\"x\\"\\n\\t\\u65e5\\u672c \\ud83d\\ude00 </a> \\?.* a=1 g\.error=boom", ` +
		`"timestamp": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{6})?\+00:00", "logger": "hindsight_api\.jsonlog", "tenant": "acme"\}` + "\n$"
	if !regexp.MustCompile(want).MatchString(out.String()) {
		t.Errorf("line %s", out.String())
	}
}

func TestFieldsAndSeverity(t *testing.T) {
	var out bytes.Buffer
	l := slog.New(New(&out, slog.LevelDebug, []string{"message", "severity", "nope"}))
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError, slog.LevelError + 4} {
		l.Log(t.Context(), level, "m")
	}
	var want strings.Builder
	for _, s := range []string{"DEBUG", "INFO", "WARNING", "ERROR", "CRITICAL"} {
		fmt.Fprintf(&want, "{\"severity\": %q, \"message\": \"m\"}\n", s)
	}
	if out.String() != want.String() {
		t.Errorf("got %s", out.String())
	}
}

func TestStandardLog(t *testing.T) {
	var out bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(New(&out, slog.LevelInfo, nil)))
	defer slog.SetDefault(prev)
	log.Print("from net/http")
	var m map[string]string
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m["message"] != "from net/http" || m["severity"] != "INFO" {
		t.Errorf("%v %v", m, err)
	}
}

const reference = `
import importlib.util, json, logging, sys
from hindsight_api.config import JsonFormatter
from hindsight_api.schema_context import _current_schema
a = json.load(sys.stdin)
if a["tenant"]:
    _current_schema.set(a["tenant"])
r = logging.LogRecord("hindsight_api.jsonlog", a["level"], "f", 1, a["message"], None, None)
print(JsonFormatter(frozenset(a["fields"]) if a["fields"] else None).format(r))
`

// TestOracle compares whole lines with the reference's formatter: HS_ORACLE=1 HS_REF_PY=<python with hindsight_api>.
func TestOracle(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against the reference")
	}
	stamp := regexp.MustCompile(`"timestamp": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{6})?\+00:00"`)
	for _, c := range []struct {
		level  slog.Level
		python int
		tenant string
		fields []string
	}{
		{slog.LevelInfo, 20, "", nil},
		{slog.LevelError, 40, "acme", nil},
		{slog.LevelWarn, 30, "acme", []string{"tenant", "message", "logger"}},
	} {
		in, err := json.Marshal(map[string]any{"level": c.python, "tenant": c.tenant, "fields": c.fields, "message": text})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Getenv("HS_REF_PY"), "-c", reference)
		cmd.Stdin, cmd.Stderr = bytes.NewReader(in), os.Stderr
		want, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		ctx := t.Context()
		if c.tenant != "" {
			ctx = fq.WithSchema(ctx, c.tenant)
		}
		slog.New(New(&got, slog.LevelInfo, c.fields)).Log(ctx, c.level, text)
		if w, g := stamp.ReplaceAllString(string(want), "TS"), stamp.ReplaceAllString(got.String(), "TS"); w != g {
			t.Errorf("reference %sport      %s", w, g)
		}
	}
}
