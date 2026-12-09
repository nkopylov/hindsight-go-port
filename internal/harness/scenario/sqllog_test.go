package scenario

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeSQL(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT  *\n\tFROM public.memory_units\n WHERE id = $1", "SELECT * FROM <schema>.memory_units WHERE id = $1"},
		{`INSERT INTO "public".chunks (a) VALUES ($1)`, `INSERT INTO <schema>.chunks (a) VALUES ($1)`},
		{"SELECT my_public.x, public_y.z FROM t", "SELECT my_public.x, public_y.z FROM t"},
		{"  BEGIN  ", "BEGIN"},
	} {
		if got := NormalizeSQL(c.in, "public"); got != c.want {
			t.Errorf("NormalizeSQL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := NormalizeSQL(`SELECT 1 FROM "tenant_a".banks, tenant_a.x`, "tenant_a"); got != "SELECT 1 FROM <schema>.banks, <schema>.x" {
		t.Errorf("tenant schema: %q", got)
	}
}

func TestStatementText(t *testing.T) {
	for _, c := range []struct {
		msg, want string
		ok        bool
	}{
		{"statement: SELECT 1", "SELECT 1", true},
		{"execute <unnamed>: SELECT $1", "SELECT $1", true},
		{"execute __asyncpg_stmt_1a__: SELECT 2", "SELECT 2", true},
		{"execute stmtcache_0123abcd: UPDATE x SET a = 1", "UPDATE x SET a = 1", true},
		{"execute S_1/C_2: SELECT 3", "SELECT 3", true},
		{"execute fetch from S_1/C_2: SELECT 4", "SELECT 4", true},
		{"duration: 1.0 ms", "", false},
		{"checkpoint starting: time", "", false},
	} {
		got, ok := statementText(c.msg)
		if got != c.want || ok != c.ok {
			t.Errorf("statementText(%q) = %q, %v; want %q, %v", c.msg, got, ok, c.want, c.ok)
		}
	}
}

func jsonlogLine(t *testing.T, db, app, sess, sev, msg, detail string) string {
	t.Helper()
	m := map[string]any{"timestamp": "2026-01-01 00:00:00.000 UTC", "dbname": db, "application_name": app,
		"session_id": sess, "error_severity": sev, "message": msg, "backend_type": "client backend"}
	if detail != "" {
		m["detail"] = detail
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConvertSQLLog(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, SQLLogJSON)
	lines := []string{
		jsonlogLine(t, "postgres", "", "s0", "LOG", "statement: SELECT now()", ""),
		jsonlogLine(t, "hindsight", HarnessAppName, "h", "LOG", "statement: "+StepMarkerSQL(StepBoot), ""),
		jsonlogLine(t, "hindsight", "", "s1", "LOG", "execute __asyncpg_stmt_1__: SELECT  *\n FROM public.banks", "Parameters: $1 = 'b'"),
		jsonlogLine(t, "hindsight", HarnessAppName, "h", "LOG", "statement: SELECT count(*) FROM async_operations", ""),
		jsonlogLine(t, "hindsight", HarnessAppName, "h", "LOG", "execute <unnamed>: "+StepMarkerSQL("it's-retain"), ""),
		jsonlogLine(t, "hindsight", "", "s1", "LOG", "statement: BEGIN", ""),
		jsonlogLine(t, "hindsight", "", "s1", "ERROR", "duplicate key value violates unique constraint", ""),
		jsonlogLine(t, "hindsight", "", "s2", "LOG", "execute <unnamed>: INSERT INTO \"public\".chunks VALUES ($1)", "Parameters: $1 = 'x'"),
		jsonlogLine(t, "hindsight", HarnessAppName, "h", "LOG", "statement: "+StepMarkerSQL(SQLEndStep), ""),
		jsonlogLine(t, "hindsight", "", "s3", "LOG", "statement: SELECT 'after end'", ""),
	}
	if err := os.WriteFile(raw, []byte(strings.Join(lines[:len(lines)-2], "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, SQLFile)
	if _, err := ConvertSQLLog(raw, out, "hindsight", "public"); !errors.Is(err, ErrNoEndMarker) {
		t.Fatalf("without the end marker: err = %v, want ErrNoEndMarker", err)
	}
	if err := os.WriteFile(raw, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := ConvertSQLLog(raw, out, "hindsight", "public")
	if err != nil {
		t.Fatal(err)
	}
	want := []SQLStatement{
		{Step: StepBoot, Session: "s1", SQL: "SELECT * FROM <schema>.banks", Params: "$1 = 'b'"},
		{Step: "it's-retain", Session: "s1", SQL: "BEGIN"},
		{Step: "it's-retain", Session: "s2", SQL: "INSERT INTO <schema>.chunks VALUES ($1)", Params: "$1 = 'x'"},
	}
	if n != len(want) {
		t.Errorf("n = %d, want %d", n, len(want))
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var got []SQLStatement
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var s SQLStatement
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d statements %+v, want %+v", len(got), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("statement %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestStepMarkerRoundTrip(t *testing.T) {
	for _, name := range []string{StepBoot, "retain-long", "it's", StepFinal} {
		got, ok := parseStepMarker(StepMarkerSQL(name))
		if !ok || got != name {
			t.Errorf("parseStepMarker(StepMarkerSQL(%q)) = %q, %v", name, got, ok)
		}
	}
	if _, ok := parseStepMarker("SELECT 1"); ok {
		t.Error("SELECT 1 parsed as a marker")
	}
}
