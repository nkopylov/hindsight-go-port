package replay

import (
	"regexp"
	"strings"
	"time"
)

// timePattern matches the instants a prompt can carry: ISO-8601 and "YYYY-MM-DD HH:MM UTC" (14 §7.3).
var timePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?(?: UTC|Z|[+-]\d{2}:\d{2})?`)

var timeLayouts = []string{"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04"}

// parseInstant reads a timePattern match; no zone means UTC (the harness runs with TZ=UTC).
func parseInstant(s string) (time.Time, bool) {
	s = strings.Replace(strings.Replace(s, " UTC", "Z", 1), " ", "T", 1)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// equalUpToNow reports whether the key objects differ only in instants that the live request read from
// the running clock, i.e. that lie in [start, now]; any other differing instant is a real difference.
func equalUpToNow(recorded, live []byte, start, now time.Time) bool {
	ra, la := timePattern.FindAllIndex(recorded, -1), timePattern.FindAllIndex(live, -1)
	if len(ra) != len(la) {
		return false
	}
	rEnd, lEnd := 0, 0
	for i := range ra {
		if string(recorded[rEnd:ra[i][0]]) != string(live[lEnd:la[i][0]]) {
			return false
		}
		rEnd, lEnd = ra[i][1], la[i][1]
		got := string(live[la[i][0]:lEnd])
		if got == string(recorded[ra[i][0]:rEnd]) {
			continue
		}
		t, ok := parseInstant(got)
		if !ok || t.Before(start.Truncate(time.Minute)) || t.After(now) {
			return false
		}
	}
	return string(recorded[rEnd:]) == string(live[lEnd:])
}

// timeTwin finds the recorded request that equals ck up to the running clock, "" if none; p.mu must be held.
func (p *Proxy) timeTwin(sc *scope, ck *ChatKey) (string, error) {
	if err := sc.scanChat(); err != nil {
		return "", err
	}
	now := p.opts.Clock.Now()
	for _, k := range sortedKeys(sc.records) {
		if rec := sc.records[k]; rec != nil && equalUpToNow(rec.compactKeyObj(), ck.KeyObj, p.started, now) {
			return k, nil
		}
	}
	return "", nil
}
