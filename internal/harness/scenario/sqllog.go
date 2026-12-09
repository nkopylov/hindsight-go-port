package scenario

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// Per-step SQL capture (plan phase 2 §4): Postgres logs every statement as jsonlog, the runner's own
// connection (application_name HarnessAppName) writes a marker at each step boundary, and
// ConvertSQLLog turns the log into sql.jsonl.
const (
	HarnessAppName = "hsrun"
	SQLLogBase     = "postgres-sql.log" // log_filename; the jsonlog output replaces .log with .json
	SQLLogJSON     = "postgres-sql.json"
	SQLFile        = "sql.jsonl"
	SQLEndStep     = "_end" // marker written after the server stopped; nothing after it is kept
	stepMarkerTag  = "hsrun-step:"
)

// ErrNoEndMarker: the log does not contain the end marker yet (the collector has not caught up).
var ErrNoEndMarker = errors.New("sql log: no end marker")

// SQLStatement is one line of sql.jsonl.
type SQLStatement struct {
	Step    string `json:"step"`
	Session string `json:"session"`
	SQL     string `json:"sql"`
	Params  string `json:"params,omitempty"`
}

// SQLLogSettings are the postgres -c settings that write the statement log into dir.
func SQLLogSettings(dir string) []string {
	return []string{"logging_collector=on", "log_destination=jsonlog", "log_directory=" + dir,
		"log_filename=" + SQLLogBase, "log_rotation_age=0", "log_rotation_size=0",
		"log_statement=all", "log_parameter_max_length=-1"}
}

// StepMarkerSQL is the statement the runner sends when a step starts.
func StepMarkerSQL(step string) string {
	return "SELECT '" + stepMarkerTag + strings.ReplaceAll(step, "'", "''") + "'"
}

func parseStepMarker(sql string) (string, bool) {
	rest, ok := strings.CutPrefix(sql, "SELECT '"+stepMarkerTag)
	if !ok {
		return "", false
	}
	rest, ok = strings.CutSuffix(rest, "'")
	if !ok {
		return "", false
	}
	return strings.ReplaceAll(rest, "''", "'"), true
}

var executePrefix = regexp.MustCompile(`^execute (?:fetch from )?\S+: `)

// statementText strips the log_statement prefix ("statement: " or "execute <name>: ").
func statementText(msg string) (string, bool) {
	if s, ok := strings.CutPrefix(msg, "statement: "); ok {
		return s, true
	}
	if loc := executePrefix.FindStringIndex(msg); loc != nil {
		return msg[loc[1]:], true
	}
	return "", false
}

// NormalizeSQL collapses whitespace and writes the schema qualifier as <schema>.
func NormalizeSQL(sql, schema string) string {
	s := strings.Join(strings.Fields(sql), " ")
	q := regexp.QuoteMeta(schema)
	return regexp.MustCompile(`(?:"`+q+`"|\b`+q+`)\.`).ReplaceAllString(s, "<schema>.")
}

type jsonlogEntry struct {
	DBName   string `json:"dbname"`
	App      string `json:"application_name"`
	Session  string `json:"session_id"`
	Severity string `json:"error_severity"`
	Message  string `json:"message"`
	Detail   string `json:"detail"`
}

// ConvertSQLLog writes the server's statements of database in the jsonlog file rawPath to outPath, each
// attributed to the step whose marker precedes it (StepBoot before the first marker), and returns
// their number. Harness connections and other databases are left out. It returns ErrNoEndMarker,
// and writes nothing, until the SQLEndStep marker is in the file.
func ConvertSQLLog(rawPath, outPath, database, schema string) (int, error) {
	f, err := os.Open(rawPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(bufio.NewReaderSize(f, 1<<20))
	step := StepBoot
	var stmts []SQLStatement
	ended := false
	for !ended {
		var e jsonlogEntry
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return 0, fmt.Errorf("%s: %w", rawPath, err)
		}
		if e.Severity != "LOG" || e.DBName != database {
			continue
		}
		text, ok := statementText(e.Message)
		if !ok {
			continue
		}
		if e.App == HarnessAppName {
			if name, ok := parseStepMarker(text); ok {
				step = name
				ended = name == SQLEndStep
			}
			continue
		}
		stmts = append(stmts, SQLStatement{Step: step, Session: e.Session, SQL: NormalizeSQL(text, schema),
			Params: strings.TrimPrefix(e.Detail, "Parameters: ")})
	}
	if !ended {
		return 0, ErrNoEndMarker
	}
	out, err := os.Create(outPath)
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriter(out)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, s := range stmts {
		if err := enc.Encode(s); err != nil {
			_ = out.Close()
			return 0, err
		}
	}
	if err := w.Flush(); err != nil {
		_ = out.Close()
		return 0, err
	}
	return len(stmts), out.Close()
}
