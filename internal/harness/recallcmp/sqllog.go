package recallcmp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/sqlequiv"
)

// Statement attribution: the harness connection (application_name MarkerApp) logs SELECT 'hsrun:<id>'
// before request <id> goes to the servers; each server's connections carry its own application_name.
const (
	MarkerApp  = "hsrun"
	EndMarker  = "_end"
	BootMarker = "_boot"
	markerTag  = "hsrun:"
)

// ErrNoEndMarker: the collector has not written the end marker yet.
var ErrNoEndMarker = errors.New("recall sql log: no end marker")

// MarkerSQL is the statement that opens request id in the log.
func MarkerSQL(id string) string {
	return "SELECT '" + markerTag + strings.ReplaceAll(id, "'", "''") + "'"
}

func parseMarker(sql string) (string, bool) {
	rest, ok := strings.CutPrefix(sql, "SELECT '"+markerTag)
	if !ok {
		return "", false
	}
	rest, ok = strings.CutSuffix(rest, "'")
	if !ok {
		return "", false
	}
	return strings.ReplaceAll(rest, "''", "'"), true
}

// LogSettings are the postgres -c settings that write the statement log as jsonlog into dir.
func LogSettings(dir string) []string {
	return []string{"logging_collector=on", "log_destination=jsonlog", "log_directory=" + dir,
		"log_filename=" + LogBase, "log_rotation_age=0", "log_rotation_size=0",
		"log_statement=all", "log_parameter_max_length=-1", "log_line_prefix=%m [%p] %a "}
}

// LogBase is log_filename; the collector writes the jsonlog output to LogJSON.
const (
	LogBase = "postgres-sql.log"
	LogJSON = "postgres-sql.json"
)

// Stmt is one statement a server sent: its text as logged and its parameters ("$1 = '…', …"), or an
// ERROR entry ("ERROR: <message>", the failing statement in Params).
type Stmt struct {
	SQL    string `json:"sql"`
	Params string `json:"params,omitempty"`
}

// recallTables are the tables recall reads; other statements (BEGIN, SET, set_config) are not compared.
var recallTables = regexp.MustCompile(`\b(memory_units|memory_links|unit_entities|entities|chunks|documents|banks|bank_aliases|attachments|pg_stats)\b`)

// quotedSchema is a quoted lowercase schema qualifier; unquoteSchema writes it the unquoted way
// Python does for such a name (DV-07).
var quotedSchema = regexp.MustCompile(`"([a-z_][a-z0-9_]*)"\.`)

func unquoteSchema(sql string) string { return quotedSchema.ReplaceAllString(sql, "$1.") }

var llmInsert = regexp.MustCompile(`(?i)^\s*INSERT\s+INTO\s+(?:"?[A-Za-z_][A-Za-z0-9_]*"?\.)?"?llm_requests"?\s`)

// Log is a parsed statement log.
type Log struct {
	// Requests: request id -> application_name -> statements on recall tables (and errors), in log order.
	Requests map[string]map[string][]Stmt
	// LLMRows: application_name -> reduced llm_requests rows over the whole run.
	LLMRows map[string][]string
}

type jsonlogEntry struct {
	DBName    string `json:"dbname"`
	App       string `json:"application_name"`
	Severity  string `json:"error_severity"`
	Message   string `json:"message"`
	Detail    string `json:"detail"`
	Statement string `json:"statement"`
}

var executePrefix = regexp.MustCompile(`^execute (?:fetch from )?\S+: `)

func statementText(msg string) (string, bool) {
	if s, ok := strings.CutPrefix(msg, "statement: "); ok {
		return s, true
	}
	if loc := executePrefix.FindStringIndex(msg); loc != nil {
		return msg[loc[1]:], true
	}
	return "", false
}

// ParseLog reads the jsonlog file of database, keeping the statements of apps. It returns
// ErrNoEndMarker until the end marker is in the file.
func ParseLog(path, database string, apps []string) (*Log, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return parseLog(f, path, database, apps)
}

func parseLog(r io.Reader, name, database string, apps []string) (*Log, error) {
	want := map[string]bool{}
	for _, a := range apps {
		want[a] = true
	}
	lg := &Log{Requests: map[string]map[string][]Stmt{}, LLMRows: map[string][]string{}}
	dec := json.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	cur := BootMarker
	ended := false
	for {
		var e jsonlogEntry
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if e.DBName != database {
			continue
		}
		if e.App == MarkerApp {
			if text, ok := statementText(e.Message); ok && e.Severity == "LOG" {
				if id, ok := parseMarker(text); ok {
					cur = id
					if id == EndMarker {
						ended = true
					}
				}
			}
			continue
		}
		if !want[e.App] {
			continue
		}
		switch e.Severity {
		case "LOG":
			text, ok := statementText(e.Message)
			if !ok {
				continue
			}
			params := strings.TrimPrefix(e.Detail, "Parameters: ")
			if llmInsert.MatchString(text) {
				row, err := reduceLLMRow(params)
				if err != nil {
					return nil, fmt.Errorf("%s: llm_requests insert of %s: %w", name, e.App, err)
				}
				if row != "" {
					lg.LLMRows[e.App] = append(lg.LLMRows[e.App], row)
				}
				continue
			}
			if ended || !recallTables.MatchString(text) {
				continue
			}
			lg.add(cur, e.App, Stmt{SQL: sqlequiv.TwoDistances(unquoteSchema(text)), Params: params})
		case "ERROR", "FATAL", "PANIC":
			if !ended {
				lg.add(cur, e.App, Stmt{SQL: e.Severity + ": " + e.Message, Params: e.Statement})
			}
		}
	}
	if !ended {
		return nil, ErrNoEndMarker
	}
	return lg, nil
}

func (lg *Log) add(req, app string, s Stmt) {
	m := lg.Requests[req]
	if m == nil {
		m = map[string][]Stmt{}
		lg.Requests[req] = m
	}
	m[app] = append(m[app], s)
}

// llm_requests columns ($n) of the reduced tuple (phase 2 G2.4): bank, operation, scope, status,
// provider, model, then the five token counts.
var llmTupleParams = []int{2, 3, 4, 10, 8, 9, 14, 15, 16, 17, 18}

// reduceLLMRow returns the reduced tuple of one inserted row, or "" for the startup connection check
// (scope verification): whether its row is written races the server's startup (H-30).
func reduceLLMRow(detail string) (string, error) {
	ps, err := ParseParams(detail)
	if err != nil {
		return "", err
	}
	t := make([]*string, len(llmTupleParams))
	for i, n := range llmTupleParams {
		if n > len(ps) {
			return "", fmt.Errorf("%d parameters, want at least %d", len(ps), n)
		}
		t[i] = ps[n-1]
	}
	if t[2] != nil && *t[2] == "verification" {
		return "", nil
	}
	b, err := json.Marshal(t)
	return string(b), err
}

// ParseParams parses a "$1 = 'a', $2 = NULL" parameter list; NULL is nil.
func ParseParams(s string) ([]*string, error) {
	var out []*string
	i := 0
	for i < len(s) {
		want := fmt.Sprintf("$%d = ", len(out)+1)
		if !strings.HasPrefix(s[i:], want) {
			return nil, fmt.Errorf("parameters at %d: want %q", i, want)
		}
		i += len(want)
		switch {
		case strings.HasPrefix(s[i:], "NULL"):
			out = append(out, nil)
			i += 4
		case i < len(s) && s[i] == '\'':
			var b strings.Builder
			i++
			for {
				j := strings.IndexByte(s[i:], '\'')
				if j < 0 {
					return nil, errors.New("parameters: unterminated literal")
				}
				b.WriteString(s[i : i+j])
				i += j + 1
				if i < len(s) && s[i] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				break
			}
			v := b.String()
			out = append(out, &v)
		default:
			return nil, fmt.Errorf("parameters at %d: want NULL or a literal", i)
		}
		if i < len(s) {
			if !strings.HasPrefix(s[i:], ", ") {
				return nil, fmt.Errorf("parameters at %d: want \", \"", i)
			}
			i += 2
		}
	}
	return out, nil
}
