package sessions

import (
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const maxFeedbackReason = 500

var (
	creditRE = pyre.MustCompile(
		`From Hindsight memory \(live session (#\d+[^)]*)\)|Hindsight thought (#\d+(?:\s*(?:/|,|and)\s*#\d+)*)\*\*`)
	dismissRE = pyre.MustCompile(`Hindsight note \(live session (#\d+[^)]*)\)` +
		`|🧠 Hindsight thoughts? (#\d+(?:\s*(?:/|,|and)\s*#\d+)*)(?!\d)\s*[—–:-]?` +
		`|^\s*>?\s*(?:[-*]\s+|\d+\.\s+)?Hindsight thoughts? (#\d+(?:\s*(?:/|,|and)\s*#\d+)*)(?!\d)\s*[—–:-]`)
	noteNumberRE = pyre.MustCompile(`#(\d+)`)
	wrongRE      = pyre.MustCompile(`(?i)[;.]\s*(?:outdated|wrong):\s*`)
	noChangeRE   = pyre.MustCompile(`(?i)[;.]\s*(?:all clear|no change):\s*`)
	knownRE      = pyre.MustCompile(`(?i)[;.]\s*already had it:\s*`)
)

// Feedback is ThoughtFeedback: what the agent said a thought did for its work.
type Feedback struct {
	Verdict string
	Reason  string
}

func firstGroup(m *pyre.Match) string {
	for i := 1; i <= m.NumGroups(); i++ {
		if g, ok := m.Group(i); ok && g != "" {
			return g
		}
	}
	return ""
}

func noteNumbers(s string) []int {
	var out []int
	for _, m := range noteNumberRE.FindIter(s, 0, -1) {
		g, _ := m.Group(1)
		n, err := strconv.Atoi(g)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}

func runeSlice(s string, from int) string {
	r := []rune(s)
	if from >= len(r) {
		return ""
	}
	return string(r[from:])
}

func cap500(s string) string { return pyfmt.Slice(s, 0, maxFeedbackReason) }

// ThoughtFeedback is thought_feedback: the verdict and reason an agent's message gives each
// thought it names, by thought number. Used wins within one message.
func ThoughtFeedback(text string) map[int]Feedback {
	out, _ := feedbackOf(text)
	return out
}

// feedbackOf is ThoughtFeedback with the numbers in the order the message names them.
func feedbackOf(text string) (map[int]Feedback, []int) {
	out := map[int]Feedback{}
	var order []int
	put := func(n int, fb Feedback) {
		if _, ok := out[n]; !ok {
			order = append(order, n)
		}
		out[n] = fb
	}
	for _, line := range pyfmt.SplitLines(text, false) {
		for _, m := range creditRE.FindIter(line, 0, -1) {
			reason := pyfmt.StripChars(runeSlice(line, m.End), " ,—:*-")
			for _, n := range noteNumbers(firstGroup(m)) {
				put(n, Feedback{Verdict: "used", Reason: cap500(reason)})
			}
		}
		for _, m := range dismissRE.FindIter(line, 0, -1) {
			rest := runeSlice(line, m.End)
			var fb Feedback
			if w := wrongRE.Search(rest, 0); w != nil {
				fb = Feedback{Verdict: "outdated", Reason: cap500(pyfmt.Strip(runeSlice(rest, w.End)))}
			} else if k := knownRE.Search(rest, 0); k != nil {
				fb = Feedback{Verdict: "known", Reason: cap500(pyfmt.Strip(runeSlice(rest, k.End)))}
			} else {
				why := rest
				if nc := noChangeRE.Search(rest, 0); nc != nil {
					why = runeSlice(rest, nc.End)
				}
				fb = Feedback{Verdict: "all_clear", Reason: cap500(pyfmt.StripChars(why, " ,—:*-"))}
			}
			for _, n := range noteNumbers(firstGroup(m)) {
				if _, ok := out[n]; !ok {
					put(n, fb)
				}
			}
		}
	}
	return out, order
}

// withoutNoteLines is _without_note_lines: the reply without the lines about a thought.
func withoutNoteLines(text string) string {
	if !strings.Contains(text, "Hindsight") {
		return text
	}
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		if creditRE.Search(line, 0) == nil && dismissRE.Search(line, 0) == nil {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}
