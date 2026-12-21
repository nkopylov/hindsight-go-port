package replay

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// The consolidation prompt numbers the existing observations O1..On and lists each fact's closest ones,
// both in the order of near-tied recall scores, which pgvector's float32 last bits change across
// platforms (H-31, H-70).
const obsSection = "### Existing observations"

var (
	obsEntry    = regexp.MustCompile(`(?m)^\{"id": "(O[0-9]+)", (.*?),?$`)
	closestLine = regexp.MustCompile(`(?m)^([ \t]*closest existing observations: )(.*)$`)
	answerObsID = regexp.MustCompile(`\\"(O[0-9]+)\\"`)
)

// obsCanon is a consolidation prompt with every observation id replaced by the observation it names.
type obsCanon struct {
	text string
	ids  map[string]string // observation (its entry without the id) -> id
}

// canonObs canonicalizes s; ok is false if s has no observation list or two entries are equal.
func canonObs(s string) (c obsCanon, ok bool) {
	head, list, found := strings.Cut(s, obsSection)
	if !found {
		return c, false
	}
	byID := map[string]string{}
	c.ids = map[string]string{}
	var entries []string
	for _, m := range obsEntry.FindAllStringSubmatch(list, -1) {
		if _, dup := c.ids[m[2]]; dup {
			return c, false
		}
		byID[m[1]], c.ids[m[2]] = m[2], m[1]
		entries = append(entries, m[2])
	}
	if len(entries) == 0 {
		return c, false
	}
	slices.Sort(entries)
	head = closestLine.ReplaceAllStringFunc(head, func(line string) string {
		m := closestLine.FindStringSubmatch(line)
		names := strings.Split(m[2], ", ")
		for i, id := range names {
			if e, ok := byID[id]; ok {
				names[i] = e
			}
		}
		slices.Sort(names)
		return m[1] + strings.Join(names, "\x00")
	})
	c.text = head + obsSection + obsEntry.ReplaceAllString(list, "") + strings.Join(entries, "\x00")
	return c, true
}

// canonKey canonicalizes the one prompt of a key object that lists observations.
func canonKey(keyObj []byte) (canon []byte, c obsCanon, ok bool) {
	var v any
	if json.Unmarshal(keyObj, &v) != nil {
		return nil, c, false
	}
	n := 0
	v = mapStrings(v, func(s string) string {
		if cs, isObs := canonObs(s); isObs {
			n++
			c = cs
			return cs.text
		}
		return s
	})
	if n != 1 {
		return nil, c, false
	}
	canon, err := json.Marshal(v)
	return canon, c, err == nil
}

func mapStrings(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		for i := range x {
			x[i] = mapStrings(x[i], f)
		}
	case map[string]any:
		for k := range x {
			x[k] = mapStrings(x[k], f)
		}
	}
	return v
}

// obsTwin finds the recorded request that equals ck up to the numbering of the observations and the
// order of the closest ones; it returns its key and the renumbering recorded id -> live id. p.mu must be held.
func (p *Proxy) obsTwin(sc *scope, ck *ChatKey) (string, map[string]string, error) {
	live, lc, ok := canonKey(ck.KeyObj)
	if !ok {
		return "", nil, nil
	}
	if err := sc.scanChat(); err != nil {
		return "", nil, err
	}
	for _, k := range sortedKeys(sc.records) {
		rec := sc.records[k]
		if rec == nil {
			continue
		}
		if canon, rc, ok := canonKey(rec.compactKeyObj()); ok && bytes.Equal(canon, live) {
			renum := map[string]string{}
			for e, id := range rc.ids {
				renum[id] = lc.ids[e]
			}
			return k, renum, nil
		}
	}
	return "", nil, nil
}

// renumberAnswer maps the observation ids the recorded answer gives as JSON string values.
func renumberAnswer(body []byte, renum map[string]string) []byte {
	return answerObsID.ReplaceAllFunc(body, func(m []byte) []byte {
		if id, ok := renum[string(m[2:len(m)-2])]; ok {
			return []byte(`\"` + id + `\"`)
		}
		return m
	})
}
