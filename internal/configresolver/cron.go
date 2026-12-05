package configresolver

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// cronValid is croniter.is_valid(expr) (croniter 7.0.0, no hash id): whether the expression
// expands. Only validity is computed; random (R) fields are checked for shape, as any draw from
// a well-formed one expands.

const (
	cronDay   = 2
	cronMonth = 3
	cronDOW   = 4
)

var (
	cronRanges   = [7][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}, {0, 59}, {1970, 2099}}
	cronLenAll   = [7]int{60, 24, 31, 12, 7, 60, 130}
	cronMonths   = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	cronWeekdays = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	cronAliases  = map[string]string{"@midnight": "0 0 * * *", "@hourly": "0 * * * *", "@daily": "0 0 * * *",
		"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *"}

	cronFieldRe      = regexp.MustCompile(`[^ \t\n\r\f\v]+`)
	cronStepRe       = regexp.MustCompile(`^([^-]+)-([^-/]+)(/([0-9]+))?$`)
	cronIntRe        = regexp.MustCompile(`^[0-9]+$`)
	cronStarOrIntRe  = regexp.MustCompile(`^([0-9]+|\*)$`)
	cronSpecialDOWRe = regexp.MustCompile(`^(((?:(?:sun|mon|tue|wed|thu|fri|sat)(?:-(?:sun|mon|tue|wed|thu|fri|sat))?)` +
		`|(?:(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)(?:-(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec))?)|[A-Za-z0-9_]+)#|l)([0-9]+)$`)
	cronNearestWeekdayRe = regexp.MustCompile(`^(?:([0-9]+)w|w([0-9]+))$`)
	cronHashRe           = regexp.MustCompile(`^(h|r)(\(([0-9]+)-([0-9]+)\))?(/([0-9]+))?$`)
	cronStarStepRe       = regexp.MustCompile(`^\*(/.+)$`)
	cronStartStepRe      = regexp.MustCompile(`^(.+)/(.+)$`)
)

func cronValid(expr string) bool {
	efl := pyfmt.Lower(expr)
	if a, ok := cronAliases[efl]; ok {
		efl = a
	}
	fields := cronFieldRe.FindAllString(efl, -1)
	if n := len(fields); n != 5 && n != 6 && n != 7 {
		return false
	}
	expanded := make([][]string, len(fields))
	nth := map[int]bool{}
	for idx, f := range fields {
		f, ok := cronHashExpand(idx, f)
		if !ok {
			return false
		}
		if strings.Contains(f, "?") {
			if f != "?" || (idx != cronDay && idx != cronDOW) {
				return false
			}
			f = "*"
		}
		res, ok := cronExpandField(idx, f, fields, nth)
		if !ok {
			return false
		}
		expanded[idx] = res
	}
	if len(nth) > 0 {
		set := map[string]bool{}
		rest := 0
		for _, v := range expanded[cronDOW] {
			if !set[v] {
				set[v] = true
				if n, err := strconv.Atoi(v); v != "*" && (err != nil || !nth[n]) {
					rest++
				}
			}
		}
		if rest > 0 && len(set) != cronLenAll[cronDOW] {
			return false
		}
	}
	return true
}

func cronHashExpand(idx int, f string) (string, bool) {
	m := cronHashRe.FindStringSubmatch(f)
	if m == nil {
		return f, true
	}
	if m[1] == "h" {
		return "", false
	}
	lo, hi := cronRanges[idx][0], cronRanges[idx][1]
	if m[2] != "" {
		b, e := cronAtoi(m[3]), cronAtoi(m[4])
		if b >= e {
			return "", false
		}
		for _, bound := range []int{b, e} {
			if v := cronAlias(bound, idx); v < lo || v > hi {
				return "", false
			}
		}
		lo = b
	}
	if m[5] != "" && cronAtoi(m[6]) == 0 {
		return "", false
	}
	return strconv.Itoa(lo), true
}

func cronAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1 << 62
	}
	return n
}

func cronAlias(v, idx int) int {
	if idx == cronDOW && v == 7 {
		return 0
	}
	return v
}

func cronAlpha(idx int, key string) (string, bool) {
	switch idx {
	case cronDay:
		if key == "l" {
			return "l", true
		}
	case cronMonth:
		if v, ok := cronMonths[key]; ok {
			return strconv.Itoa(v), true
		}
	case cronDOW:
		if v, ok := cronWeekdays[key]; ok {
			return strconv.Itoa(v), true
		}
	}
	return "", false
}

func cronExpandField(idx int, f string, fields []string, nthSeen map[int]bool) ([]string, bool) {
	queue := strings.Split(f, ",")
	var res []string
	seen := map[string]bool{}
	for len(queue) > 0 {
		e := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		nth := ""
		if idx == cronDOW {
			if m := cronSpecialDOWRe.FindStringSubmatch(e); m != nil {
				if he := m[2]; he != "" {
					e = he
					if n := cronAtoi(m[3]); n < 1 || n > 5 {
						return nil, false
					}
					nth = m[3]
				} else {
					e, nth = m[3], "l"
				}
			}
		}
		if idx == cronDay {
			if m := cronNearestWeekdayRe.FindStringSubmatch(e); m != nil {
				d := cronAtoi(m[1] + m[2])
				if d < 1 || d > 31 || len(queue) > 0 || len(res) > 0 {
					return nil, false
				}
				res = append(res, strconv.Itoa(d))
				continue
			}
		}
		t := cronStarStepRe.ReplaceAllString(e, strconv.Itoa(cronRanges[idx][0])+"-"+strconv.Itoa(cronRanges[idx][1])+"$1")
		m := cronStepRe.FindStringSubmatch(t)
		startWithStep := false
		if m == nil {
			t = cronStartStepRe.ReplaceAllString(e, "$1-"+strconv.Itoa(cronRanges[idx][1])+"/$2")
			m = cronStepRe.FindStringSubmatch(t)
			startWithStep = m != nil
		}
		if m != nil {
			lowS, highS, stepS := m[1], m[2], m[4]
			if stepS == "" {
				stepS = "1"
			}
			if idx == cronDay && highS == "l" {
				highS = "31"
			}
			var ok bool
			if !cronIntRe.MatchString(lowS) {
				if lowS, ok = cronAlpha(idx, lowS); !ok {
					return nil, false
				}
			}
			if !cronIntRe.MatchString(highS) {
				if highS, ok = cronAlpha(idx, highS); !ok {
					return nil, false
				}
			}
			step := cronAtoi(stepS)
			if step == 0 || !cronIntRe.MatchString(lowS) || !cronIntRe.MatchString(highS) {
				return nil, false
			}
			low, high := cronAlias(cronAtoi(lowS), idx), cronAlias(cronAtoi(highS), idx)
			if max(low, high) > max(cronRanges[idx][0], cronRanges[idx][1]) {
				return nil, false
			}
			if low == high && !startWithStep {
				low, high = cronRanges[idx][0], cronRanges[idx][1]
			}
			var rng []int
			switch {
			case startWithStep && low == high:
				rng = []int{low}
			case low > high:
				for v := low; v <= cronRanges[idx][1]; v += step {
					rng = append(rng, v)
				}
				for v := cronRanges[idx][0]; v <= high; v += step {
					rng = append(rng, v)
				}
			default:
				for v := low; v <= high; v += step {
					rng = append(rng, v)
				}
			}
			for _, v := range rng {
				item := strconv.Itoa(v)
				if idx == cronDOW && nth != "" && nth != "l" {
					item += "#" + nth
				}
				if !seen[item] {
					queue = append(queue, item)
				}
			}
			for _, v := range rng {
				item := strconv.Itoa(v)
				if idx == cronDOW && nth != "" && nth != "l" {
					item += "#" + nth
				}
				seen[item] = true
			}
			continue
		}
		if strings.HasPrefix(t, "-") {
			return nil, false
		}
		val := t
		if !cronStarOrIntRe.MatchString(t) {
			var ok bool
			if val, ok = cronAlpha(idx, t); !ok {
				return nil, false
			}
		}
		if val != "*" && val != "l" {
			n := cronAlias(cronAtoi(val), idx)
			if n < cronRanges[idx][0] || n > cronRanges[idx][1] {
				return nil, false
			}
			val = strconv.Itoa(n)
			if idx == cronDOW && nth != "" {
				nthSeen[n] = true
			}
		}
		res = append(res, val)
	}
	uniq := map[string]bool{}
	var out []string
	for _, v := range res {
		if !uniq[v] {
			uniq[v] = true
			out = append(out, v)
		}
	}
	if len(out) == cronLenAll[idx] {
		if (idx != cronDay || strings.Contains(fields[cronDOW], "*")) && (idx != cronDOW || strings.Contains(fields[cronDay], "*")) {
			out = []string{"*"}
		}
	}
	return out, true
}
