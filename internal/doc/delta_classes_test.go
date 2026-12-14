package doc

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	decodeMsgs = []string{"Expecting value", "Expecting ',' delimiter", "Expecting ':' delimiter", "Expecting property name enclosed in double quotes",
		"Extra data", "Invalid control character at", "Unterminated string starting at", `Invalid \escape`, `Invalid \uXXXX escape`,
		"Unexpected UTF-8 BOM (decode using utf-8-sig)"}
	decodeRx    = regexp.MustCompile(`^(.*): line \d+ column \d+ \(char \d+\)$`)
	strayRx     = regexp.MustCompile(`^the reply has top-level key\(s\) \[.*\] beside operations; every operation must be one more object inside the operations array, never keys next to it$`)
	digitsRx    = regexp.MustCompile(`^Exceeds the limit \(4300 digits\) for integer string conversion: value has \d+ digits; use sys\.set_int_max_str_digits\(\) to increase the limit$`)
	notListRx   = regexp.MustCompile(`^operations must be a list, got <class '(str|int|float|bool|dict|NoneType)'>$`)
	belongsRx   = regexp.MustCompile(`^block_id .* belongs to section .*, not .*$`)
	rejectedRx  = regexp.MustCompile(`^- operation at index \d+: (.*)$`)
	unreachRx   = regexp.MustCompile(`^- (.*?); you sent: `)
	unreachPfxs = []string{"unknown section_id: ", "unknown block_id: ", "unknown after_section_id: "}
)

// rejectionClasses splits a rejected operation's error into its "loc: msg" items and names the
// class of each; ok is false when an item is not one ParseOperation produces.
func rejectionClasses(e string) ([]string, bool) {
	var out []string
	for e != "" {
		i := strings.Index(e, ": ")
		if i < 0 {
			return out, false
		}
		loc, rest := e[:i], e[i+2:]
		if loc != "(operation)" {
			kind, field, _ := strings.Cut(loc, ".")
			if _, ok := opFields[kind]; !ok || field == "" {
				return out, false
			}
		}
		var msg string
		switch {
		case strings.HasPrefix(rest, msgTagPrefix):
			j := strings.Index(rest, msgTagSuffix)
			if j < 0 {
				return out, false
			}
			msg, rest = "union_tag_invalid", rest[j+len(msgTagSuffix):]
		default:
			for _, m := range fieldMessages {
				if rest == m || strings.HasPrefix(rest, m+"; ") {
					msg, rest = m, rest[len(m):]
					break
				}
			}
			if msg == "" {
				return out, false
			}
		}
		shape := "(operation)"
		if loc != "(operation)" {
			kind, field, _ := strings.Cut(loc, ".")
			if f, _, _ := strings.Cut(field, "."); contains(opFields[kind], f) {
				shape = kind + "." + field
			} else {
				shape = kind + ".<extra>"
			}
		}
		out = append(out, "pydantic "+shape+": "+msg)
		rest = strings.TrimPrefix(rest, "; ")
		e = rest
	}
	return out, true
}

func singleErrorClass(e string) (string, bool) {
	if m := decodeRx.FindStringSubmatch(e); m != nil && contains(decodeMsgs, m[1]) {
		return "JSONDecodeError " + m[1], true
	}
	switch {
	case e == msgNoOperations:
		return "ValueError no operations", true
	case strayRx.MatchString(e):
		return "ValueError stray keys", true
	case digitsRx.MatchString(e):
		return "ValueError int digits", true
	case notListRx.MatchString(e):
		return "TypeError operations not a list", true
	}
	return "", false
}

func reasonClass(r string) (string, bool) {
	for _, p := range unreachPfxs {
		if strings.HasPrefix(r, p) {
			return "skip " + strings.TrimSuffix(p, ": "), true
		}
	}
	switch {
	case belongsRx.MatchString(r):
		return "skip belongs to another section", true
	case r == "block text is empty":
		return "skip empty text", true
	}
	return "", false
}

// correctionClasses names the error class of every failure a correction turn quotes and lists
// the quoted failures this package cannot produce.
func correctionClasses(prompt string) (classes, uncovered []string) {
	add := func(c string, ok bool, line string) {
		if ok {
			classes = append(classes, c)
		} else {
			uncovered = append(uncovered, line)
		}
	}
	switch {
	case strings.HasPrefix(prompt, correctionOpening):
		body := strings.TrimPrefix(prompt, correctionOpening+"\n\n")
		body, _, _ = strings.Cut(body, "\n\n"+correctionClosing)
		if single, ok := strings.CutPrefix(body, "What failed: "); ok {
			c, ok := singleErrorClass(single)
			add(c, ok, single)
			return
		}
		for _, line := range strings.Split(strings.TrimPrefix(body, "What failed:\n"), "\n") {
			if m := rejectedRx.FindStringSubmatch(line); m != nil {
				cs, ok := rejectionClasses(m[1])
				classes = append(classes, cs...)
				if !ok {
					uncovered = append(uncovered, line)
				}
			}
		}
	case strings.HasPrefix(prompt, unreachableAllOpening), strings.HasPrefix(prompt, unreachableSomeOpening):
		body, _, _ := strings.Cut(prompt, "\n\nThe document's sections are:")
		for _, line := range strings.Split(body, "\n") {
			if m := unreachRx.FindStringSubmatch(line); m != nil {
				c, ok := reasonClass(m[1])
				add(c, ok, line)
			}
		}
	default:
		uncovered = append(uncovered, "not a correction turn: "+headOf(prompt))
	}
	return
}

func headOf(s string) string {
	if len(s) > 120 {
		return s[:120]
	}
	return s
}

// TestCorrectionClasses checks that every correction turn in HS_CORRECTION_TEXTS (JSON lines of
// prompt strings, written by scripts/p5/correction-classes.sh) quotes only failures this package
// produces. Without the variable it runs on the delta correction goldens.
func TestCorrectionClasses(t *testing.T) {
	var prompts []string
	if path := os.Getenv("HS_CORRECTION_TEXTS"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			prompts = append(prompts, decoded(t, sc.Text()).(string))
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, b := range []string{"delta.correction", "delta.unreachable_correction"} {
			files, _ := filepath.Glob(filepath.Join("../../testdata/prompts/golden", b, "*.out"))
			for _, f := range files {
				raw, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				msgs := decoded(t, string(raw)).([]any)
				last, _ := msgs[len(msgs)-1].(*pyjson.OrderedMap).Get("content")
				prompts = append(prompts, last.(string))
			}
		}
		if len(prompts) != 13 {
			t.Fatalf("%d golden prompts, want 13", len(prompts))
		}
	}
	counts := map[string]int{}
	for _, p := range prompts {
		classes, uncovered := correctionClasses(p)
		for _, c := range classes {
			counts[c]++
		}
		for _, u := range uncovered {
			t.Errorf("uncovered: %s", u)
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("%5d  %s", counts[k], k)
	}
	t.Logf("%d correction turns, %d classes", len(prompts), len(keys))
}
