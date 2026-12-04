package main

import (
	"bufio"
	"os"
	"regexp"
	"strings"
)

// logRecord is one message of the Postgres stderr log (default log_line_prefix '%m [%p] ');
// continuation lines of a multi-line statement are joined with "\n" and their leading tab dropped.
type logRecord struct {
	PID   string
	Level string
	Msg   string
}

var logHead = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? \S+ \[(\d+)\] ([A-Z]+):  (.*)$`)

// readLog parses the log from byte offset from.
func readLog(path string, from int64) ([]logRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(from, 0); err != nil {
		return nil, err
	}
	var recs []logRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := logHead.FindStringSubmatch(line); m != nil {
			recs = append(recs, logRecord{PID: m[1], Level: m[2], Msg: m[3]})
			continue
		}
		if len(recs) > 0 {
			recs[len(recs)-1].Msg += "\n" + strings.TrimPrefix(line, "\t")
		}
	}
	return recs, sc.Err()
}

// statement returns the SQL of a log_statement record ("statement: …" or "execute <name>: …").
func statement(r logRecord) (string, bool) {
	if r.Level != "LOG" {
		return "", false
	}
	if s, ok := strings.CutPrefix(r.Msg, "statement: "); ok {
		return s, true
	}
	if strings.HasPrefix(r.Msg, "execute ") {
		if _, s, ok := strings.Cut(r.Msg, ": "); ok {
			return s, true
		}
	}
	return "", false
}

var logParam = regexp.MustCompile(`\$(\d+) = (?:'((?:[^']|'')*)'|NULL)`)

// params parses a "Parameters: $1 = '…', …" DETAIL record.
func params(r logRecord) map[string]string {
	out := map[string]string{}
	if r.Level != "DETAIL" || !strings.HasPrefix(r.Msg, "Parameters: ") {
		return out
	}
	for _, m := range logParam.FindAllStringSubmatch(r.Msg, -1) {
		out["$"+m[1]] = strings.ReplaceAll(m[2], "''", "'")
	}
	return out
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
