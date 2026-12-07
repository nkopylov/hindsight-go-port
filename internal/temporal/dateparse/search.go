package dateparse

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

var (
	reTranslatedRelative = temporal.RxCompile(`\bin \d+ (?:` + units + `)s?\b|\b\d+ (?:` + units + `)s? ago\b`)
	reNonMeridiemAM      = temporal.RxCompile(`(?<!\b(?:0?[1-9]|1[0-2])(?:[:.][0-5]\d)?\s*)\bam\b|\bam(?=\d)`)
	reTrailingQuantity   = temporal.RxCompile(`\s((?:in )?(\d+) ((?:` + units + `)s?(?: (?:ago|in))?))$`)
	reGluedRelative      = temporal.RxCompile(`in \d+ (?:` + units + `)s?(?![a-z])|(?<![\d.])\d+ ?(?:` + units + `)s? ago(?![a-z])`)
	reNumericDate        = temporal.RxCompile(`\d[-/.]\d+[-/.]\d`)
)

const (
	separators        = punctuation + "，、 "
	strippedChars     = " .,:：-'\""
	maxTrailingWords  = 3
	maxContextWords   = 3
	maxQuantitySplits = 8
	maxExpressionCuts = 50
	maxQuantityWords  = 16
)

// Searcher finds the dates of en, ru and de text.
type Searcher struct{}

// SearchParse returns the dates of text in language, relative to ref and preferring the past,
// as naive times.
func (Searcher) SearchParse(language, text string, ref time.Time) ([]temporal.DateMatch, error) {
	l, ok := locales[language]
	if !ok {
		return nil, fmt.Errorf("dateparse: unsupported language %q", language)
	}
	s := &search{l: l, p: enParser{ref: ref}}
	translated, original := l.translateSearch(text)
	dates, substrings := s.parseFoundObjects(translated, original, maxQuantitySplits)
	substrings = trimConnectors(text, substrings, l.skip)
	out := make([]temporal.DateMatch, len(dates))
	for i, d := range dates {
		out[i] = temporal.DateMatch{Span: substrings[i], Date: d}
	}
	return out, nil
}

type search struct {
	l *Locale
	p enParser
}

func isWeekdayModifier(w string) bool {
	return slices.Contains(weekdayModifiers, strings.Trim(pyfmt.Strip(w), punctuation))
}

func hasWeekdayModifier(s string) bool {
	return slices.ContainsFunc(pyfmt.Split(s), isWeekdayModifier)
}

func (s *search) parseItem(item string) dateData {
	item = strings.ReplaceAll(item, "ngày", "")
	item = subEmpty(reNonMeridiemAM, item)
	return s.p.getDateData(item)
}

func runeLen(s string) int { return pyfmt.Len(s) }

func (s *search) parseFoundObjects(toParse, original []string, quantityLeft int) ([]time.Time, []string) {
	var dates []time.Time
	var subs []string
	for i, item := range toParse {
		if runeLen(item) <= 2 {
			continue
		}
		var splits [][2][]string
		if d := s.parseItem(item); d.date != nil {
			splits = s.splitOffNumericDate(item, original[i])
			if len(splits) == 0 {
				dates = append(dates, *d.date)
				subs = append(subs, cleanSubstring(original[i], s.l.skip))
				continue
			}
		} else {
			if quantityLeft > 0 {
				if qs, ok := s.splitOffTrailingQuantity(item, original[i]); ok {
					d2, s2 := s.parseFoundObjects(qs[0], qs[1], quantityLeft-1)
					dates = append(dates, d2...)
					subs = append(subs, s2...)
					continue
				}
			}
			splits = s.splitIfNotParsed(item, original[i])
			if len(splits) == 0 {
				continue
			}
		}
		type part struct {
			date            *time.Time
			sub, tr, origPt string
		}
		var candidates [][]part
		for _, sp := range splits {
			var cur []part
			for j, jtem := range sp[0] {
				if runeLen(jtem) <= 2 {
					continue
				}
				cur = append(cur, part{s.parseItem(jtem).date, cleanSubstring(sp[1][j], s.l.skip), jtem, sp[1][j]})
			}
			candidates = append(candidates, cur)
		}
		best := -1
		var bestKey [3]float64
		for k, cur := range candidates {
			n := len(cur)
			notParsed, noDigits := 0, 0
			for _, pt := range cur {
				if pt.date == nil {
					notParsed++
				}
				if !slices.ContainsFunc([]rune(pt.sub), func(r rune) bool { return temporal.PyIsDigit(string(r)) }) {
					noDigits++
				}
			}
			key := [3]float64{0, float64(n), 0}
			if notParsed != 0 {
				key[0] = float64(notParsed) / float64(n)
			}
			if noDigits != 0 {
				key[2] = float64(noDigits) / float64(n)
			}
			if best < 0 || lessKey(key, bestKey) {
				best, bestKey = k, key
			}
		}
		for _, pt := range candidates[best] {
			if pt.date != nil {
				dates = append(dates, *pt.date)
				subs = append(subs, pt.sub)
				continue
			}
			if pt.tr == item || !hasWeekdayModifier(pt.tr) {
				continue
			}
			d2, s2 := s.parseFoundObjects([]string{pt.tr}, []string{pt.origPt}, quantityLeft)
			dates = append(dates, d2...)
			subs = append(subs, s2...)
		}
	}
	return dates, subs
}

func lessKey(a, b [3]float64) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func (s *search) splitOffNumericDate(item, original string) [][2][]string {
	irs := []rune(item)
	for _, m := range reGluedRelative.FindIter(item, 0, -1) {
		before := strings.Trim(string(irs[:m.Start]), separators)
		after := strings.Trim(string(irs[m.End:]), separators)
		if (before != "") == (after != "") {
			continue
		}
		date := before
		if date == "" {
			date = after
		}
		if reNumericDate.Search(date, 0) == nil || reGluedRelative.Search(date, 0) != nil || s.p.getDateData(date).date == nil {
			continue
		}
		expression := strings.ReplaceAll(m.Text(), " ", "")
		ors := []rune(original)
		tried := 0
		for size := 1; size < len(ors) && tried < maxExpressionCuts; size++ {
			cut := size
			if before != "" {
				cut = len(ors) - size
			}
			if isPyAlnum(ors[cut-1]) && isPyAlnum(ors[cut]) {
				continue
			}
			tried++
			var origDate, origExpr string
			if before != "" {
				origDate, origExpr = string(ors[:cut]), string(ors[cut:])
			} else {
				origDate, origExpr = string(ors[cut:]), string(ors[:cut])
			}
			tr, _ := s.l.translateSearch(strings.Trim(origExpr, separators))
			if strings.ReplaceAll(strings.Join(tr, ""), " ", "") == expression {
				parts := []string{date, m.Text()}
				originals := []string{strings.Trim(origDate, separators), strings.Trim(origExpr, separators)}
				if after != "" {
					slices.Reverse(parts)
					slices.Reverse(originals)
				}
				return [][2][]string{{parts, originals}}
			}
		}
	}
	return nil
}

func (s *search) splitOffTrailingQuantity(item, original string) ([2][]string, bool) {
	m := reTrailingQuantity.Search(item, 0)
	if m == nil {
		return [2][]string{}, false
	}
	quantity, number, unit := group(m, 1), group(m, 2), group(m, 3)
	if smallNumber(number) {
		return [2][]string{}, false
	}
	translate := func(words []string) []string {
		tr, _ := s.l.translateSearch(strings.Join(words, " "))
		return tr
	}
	words := pyfmt.Split(original)
	skipped := 0
	for skipped < len(words) && s.l.translateText(words[len(words)-1-skipped]) == "" {
		skipped++
	}
	for size := 2 + skipped; size < min(len(words), skipped+maxQuantityWords+1); size++ {
		expr := words[len(words)-size:]
		if slices.ContainsFunc([]rune(expr[0]), func(r rune) bool { return temporal.PyIsDigit(string(r)) }) {
			break
		}
		rest := translate(expr[1:])
		if len(rest) == 1 && rest[0] != quantity && strings.HasSuffix(" "+rest[0], " "+unit) &&
			slices.Equal(translate(expr), []string{quantity}) {
			date := slices.Clone(words[:len(words)-size])
			for len(date) > 0 && s.l.translateText(date[len(date)-1]) == "" {
				date = date[:len(date)-1]
			}
			irs := []rune(item)
			return [2][]string{
				{string(irs[:m.Start]), quantity},
				{strings.TrimRight(strings.Join(date, " "), punctuation), strings.Join(expr, " ")},
			}, true
		}
	}
	return [2][]string{}, false
}

func (s *search) splitOffLeadingNumber(item, original string) [][2][]string {
	number, rest, _ := strings.Cut(item, " ")
	origNumber, origRest, _ := strings.Cut(original, " ")
	if !temporal.PyIsDigit(number) || number != origNumber || s.p.getDateData(rest).date == nil {
		return nil
	}
	return [][2][]string{{{number, rest}, {origNumber, origRest}}}
}

func joinWeekdayModifiers(items, originals []string, sep string) ([]string, []string) {
	var ij, oj []string
	after := false
	for k := range items {
		if after {
			ij[len(ij)-1] += sep + items[k]
			oj[len(oj)-1] += sep + originals[k]
		} else {
			ij = append(ij, items[k])
			oj = append(oj, originals[k])
		}
		after = isWeekdayModifier(items[k])
	}
	return ij, oj
}

func splitBy(item, original, sep string) [][2][]string {
	ia, oa := joinWeekdayModifiers(strings.Split(item, sep), strings.Split(original, sep), sep)
	out := [][2][]string{{ia, oa}}
	if len(ia) <= 3 {
		return out
	}
	for n := 2; n < 4; n++ {
		var ip, op []string
		for j := 0; j < len(ia); j += n {
			e := min(j+n, len(ia))
			ip = append(ip, strings.Join(ia[j:e], sep))
			op = append(op, strings.Join(oa[j:e], sep))
		}
		out = append(out, [2][]string{ip, op})
	}
	return out
}

func (s *search) splitIfNotParsed(item, original string) [][2][]string {
	splits := s.splitOffLeadingNumber(item, original)
	misaligned := false
	for _, sep := range []string{",", "،", "——", "—", "–", ".", " "} {
		if !strings.Contains(item, sep) || strings.Count(item, sep) != strings.Count(original, sep) {
			continue
		}
		if sep == " " && item != original && slices.ContainsFunc(pyfmt.Split(original), func(w string) bool {
			return pyfmt.Strip(s.l.translateText(w)) == ""
		}) {
			misaligned = true
			continue
		}
		splits = append(splits, splitBy(item, original, sep)...)
	}
	if len(splits) == 0 || misaligned {
		extra := s.splitByRelativeExpression(item, original)
		if len(extra) == 0 {
			extra = s.splitAroundSkippedWords(item, original)
		}
		splits = append(splits, extra...)
	}
	return splits
}

func (s *search) splitByRelativeExpression(item, original string) [][2][]string {
	if reTranslatedRelative.Search(item, 0) == nil {
		return nil
	}
	words := pyfmt.Split(original)
	var kept []int
	for i, w := range words {
		if pyfmt.Strip(s.l.translateText(w)) != "" {
			kept = append(kept, i)
		}
	}
	irs := []rune(item)
	var out [][2][]string
	for _, m := range reTranslatedRelative.FindIter(item, 0, -1) {
		type cut struct {
			at        int
			dateFirst bool
		}
		var cuts []cut
		if len(pyfmt.Split(string(irs[m.End:]))) <= maxTrailingWords {
			cuts = append(cuts, cut{m.Start, true})
		}
		if pyfmt.Strip(string(irs[:m.Start])) == "" {
			var later []int
			for k, r := range irs {
				if r == ' ' && k > m.End {
					later = append(later, k)
				}
			}
			cuts = append(cuts, cut{m.End, false})
			for _, k := range later[:min(len(later), maxTrailingWords)] {
				cuts = append(cuts, cut{k, false})
			}
		}
		dateAfterFound := false
		for _, c := range cuts {
			parts := []string{pyfmt.Strip(string(irs[:c.at])), pyfmt.Strip(string(irs[c.at:]))}
			if parts[0] == "" || parts[1] == "" || dateAfterFound && !c.dateFirst {
				continue
			}
			date, exprPart := parts[0], parts[1]
			if !c.dateFirst {
				date, exprPart = parts[1], parts[0]
			}
			size := len(pyfmt.Split(date))
			if size >= len(kept) {
				continue
			}
			boundary := size
			if !c.dateFirst {
				boundary = len(kept) - size
			}
			gapStart, gapEnd := kept[boundary-1]+1, kept[boundary]
			ranges := [][2]int{{gapEnd, len(words)}, {gapStart, len(words)}}
			if !c.dateFirst {
				ranges = [][2]int{{0, gapStart}, {0, gapEnd}}
			}
			expression, found := "", false
			for _, r := range ranges {
				expression = strings.Join(words[r[0]:r[1]], " ")
				tr, _ := s.l.translateSearch(expression)
				if strings.ReplaceAll(strings.Join(tr, " "), " ", "") == strings.ReplaceAll(exprPart, " ", "") {
					found = true
					break
				}
			}
			if !found {
				continue
			}
			if s.p.getDateData(parts[0]).date == nil || s.p.getDateData(parts[1]).date == nil {
				continue
			}
			var dateOrig string
			if c.dateFirst {
				dateOrig = strings.Join(words[:kept[boundary-1]+1], " ")
				out = append(out, [2][]string{parts, {dateOrig, expression}})
			} else {
				dateOrig = strings.Join(words[kept[boundary]:], " ")
				dateAfterFound = true
				out = append(out, [2][]string{parts, {expression, dateOrig}})
			}
		}
	}
	return out
}

func (s *search) splitAroundSkippedWords(item, original string) [][2][]string {
	words := pyfmt.Split(original)
	var kept []int
	var translations []string
	start := 0
	for i := range words {
		cs := max(start, i-maxContextWords)
		tr := pyfmt.Split(s.l.translateText(strings.Join(words[cs:i+1], " ")))
		if len(tr) > 1 {
			return nil
		}
		if len(tr) > 0 {
			kept = append(kept, i)
			translations = append(translations, tr...)
			start = i + 1
		}
	}
	itemWords := pyfmt.Split(item)
	if len(kept) == len(words) || len(kept) != len(itemWords) {
		return nil
	}
	for _, w := range itemWords {
		if temporal.PyIsDigit(w) && !slices.Contains(translations, w) {
			return nil
		}
	}
	var unitsList [][]int
	for k := range kept {
		join := false
		if k > 0 {
			if isWeekdayModifier(itemWords[k-1]) {
				join = true
			} else if k > 1 && isWeekdayModifier(itemWords[k-2]) {
				for _, w := range words[kept[k-1]+1 : kept[k]] {
					if pyfmt.Lower(w) == "of" {
						join = true
					}
				}
			}
		}
		if join {
			unitsList[len(unitsList)-1] = append(unitsList[len(unitsList)-1], k)
		} else {
			unitsList = append(unitsList, []int{k})
		}
	}
	sizes := []int{1}
	if len(unitsList) > 3 {
		sizes = []int{1, 2, 3}
	}
	var out [][2][]string
	for _, size := range sizes {
		var ip, op []string
		for st := 0; st < len(unitsList); st += size {
			var g []int
			for _, u := range unitsList[st:min(st+size, len(unitsList))] {
				g = append(g, u...)
			}
			ip = append(ip, strings.Join(itemWords[g[0]:g[len(g)-1]+1], " "))
			op = append(op, strings.Join(words[kept[g[0]]:kept[g[len(g)-1]]+1], " "))
		}
		out = append(out, [2][]string{ip, op})
	}
	return out
}

// cleanSubstring strips the punctuation and skipped non-word tokens around sub, keeping a closing
// bracket opened within it.
func cleanSubstring(sub string, skip map[string]bool) string {
	rs := []rune(sub)
	start, end := 0, len(rs)
	brackets := map[rune]int{}
	for _, c := range "()[]" {
		brackets[c] = strings.Count(sub, string(c))
	}
	drop := func(first, last int) {
		for c := range brackets {
			brackets[c] -= strings.Count(string(rs[first:last]), string(c))
		}
	}
	isSkippedWord := func(w string) bool {
		return skip[w] && !slices.ContainsFunc([]rune(w), isPyAlnum)
	}
	for {
		for start < end && strings.ContainsRune(strippedChars, rs[start]) {
			start++
		}
		for end > start && strings.ContainsRune(strippedChars, rs[end-1]) {
			end--
		}
		for start < end && (rs[start] == '(' || rs[start] == '[') {
			brackets[rs[start]]--
			start++
		}
		if end > start {
			closing := rs[end-1]
			if closing == ')' && brackets[')'] > brackets['('] || closing == ']' && brackets[']'] > brackets['['] {
				brackets[closing]--
				end--
				continue
			}
		}
		firstSpace := -1
		for k := start; k < end; k++ {
			if rs[k] == ' ' {
				firstSpace = k
				break
			}
		}
		if firstSpace < 0 {
			return string(rs[start:end])
		}
		if firstSpace+1 < end && isSkippedWord(string(rs[start:firstSpace])) {
			drop(start, firstSpace+1)
			start = firstSpace + 1
			continue
		}
		lastSpace := -1
		for k := end - 1; k >= start; k-- {
			if rs[k] == ' ' {
				lastSpace = k
				break
			}
		}
		if lastSpace > start {
			if isSkippedWord(string(rs[lastSpace+1 : end])) {
				drop(lastSpace, end)
				end = lastSpace
				continue
			}
		}
		return string(rs[start:end])
	}
}

func isPyAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func smallNumber(n string) bool {
	v := 0
	for _, r := range n {
		v = v*10 + temporal.DecimalValue(string(r))
		if v > 12 {
			return false
		}
	}
	return true
}

// trimConnectors drops the skipped words ending a substring that the next one follows right away.
func trimConnectors(text string, subs []string, skip map[string]bool) []string {
	trs := []rune(text)
	positions := make([]int, len(subs))
	start := 0
	for i, sub := range subs {
		positions[i] = findFrom(trs, []rune(sub), start)
		if positions[i] >= 0 {
			start = positions[i] + pyfmt.Len(sub)
		}
	}
	out := slices.Clone(subs)
	for i := 0; i+1 < len(subs); i++ {
		pos, next := positions[i], positions[i+1]
		if pos < 0 || next < 0 {
			continue
		}
		gapStart := pos + pyfmt.Len(subs[i])
		gap := ""
		if gapStart < next {
			gap = string(trs[gapStart:next])
		}
		if strings.Trim(gap, " ([{\"'") != "" {
			continue
		}
		words := strings.Split(subs[i], " ")
		for len(words) > 1 && skip[pyfmt.Lower(words[len(words)-1])] {
			words = words[:len(words)-1]
		}
		out[i] = strings.Join(words, " ")
	}
	return out
}

func findFrom(hay, needle []rune, start int) int {
	if start > len(hay) {
		return -1
	}
	for i := start; i+len(needle) <= len(hay); i++ {
		if slices.Equal(hay[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}
