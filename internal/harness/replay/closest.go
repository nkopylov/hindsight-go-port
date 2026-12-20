package replay

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

const closestPrefix = "closest existing observations: "

// closestLine matches, inside the compact key JSON, the ids the consolidation prompt lists under a fact in
// the order of that fact's recall scores.
var closestLine = regexp.MustCompile(closestPrefix + `[^\\"]*`)

// sortClosest sorts the ids of every closestLine match.
func sortClosest(b []byte) []byte {
	return closestLine.ReplaceAllFunc(b, func(m []byte) []byte {
		ids := strings.Split(string(m[len(closestPrefix):]), ", ")
		slices.Sort(ids)
		return []byte(closestPrefix + strings.Join(ids, ", "))
	})
}

// closestTwin finds the recorded request that equals ck up to the order of the ids on its closest lines,
// "" if none; p.mu must be held.
func (p *Proxy) closestTwin(sc *scope, ck *ChatKey) (string, error) {
	if !closestLine.Match(ck.KeyObj) {
		return "", nil
	}
	if err := sc.scanChat(); err != nil {
		return "", err
	}
	live := sortClosest(ck.KeyObj)
	for _, k := range sortedKeys(sc.records) {
		if rec := sc.records[k]; rec != nil && bytes.Equal(sortClosest(rec.compactKeyObj()), live) {
			return k, nil
		}
	}
	return "", nil
}
