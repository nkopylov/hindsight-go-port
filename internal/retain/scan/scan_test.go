package scan

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// test_retain_scan.py (upstream 8c67c156b), the cases on this package.

func session(n int) string {
	var lines []string
	for i := range n {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		lines = append(lines, fmt.Sprintf(`{"role": %q, "content": "turn %d"}`, role, i))
	}
	return strings.Join(lines, "\n")
}

func span(lo, hi int) []int {
	var out []int
	for i := lo; i < hi; i++ {
		out = append(out, i)
	}
	return out
}

func mustTurns(t *testing.T, content string) []Turn {
	t.Helper()
	turns, err := ParseTurns(TurnLines(content))
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

func TestParseTurnsDropsRepeatedBoilerplateAfterFirstAndKeepsTimestamps(t *testing.T) {
	rules := "RULES: reply in JSON"
	var lines []string
	for i := range 6 {
		lines = append(lines, fmt.Sprintf(`{"role": "user", "content": "q%d\n%s"}`, i, rules))
	}
	turns := mustTurns(t, strings.Join(lines, "\n"))
	if turns[0].Text != "q0\n"+rules || turns[1].Text != "q1" {
		t.Fatalf("got %q, %q", turns[0].Text, turns[1].Text)
	}
	dated, err := ParseTurns([]string{`{"role": "user", "content": "hi", "timestamp": "2023-05-08T13:56:00Z"}`})
	if err != nil {
		t.Fatal(err)
	}
	if dated[0].At != "2023-05-08T13:56:00Z" || !strings.Contains(Outline(dated, 0), "2023-05-08T13:56") {
		t.Fatalf("got %+v", dated)
	}
}

func TestPiecesCoverEveryTurnOnceAndJoinTinyTails(t *testing.T) {
	turns := mustTurns(t, session(12))
	cases := []struct {
		starts []int
		want   [][]int
	}{
		{[]int{0, 5, 10, 99, -1}, [][]int{span(0, 5), span(5, 12)}},
		{[]int{1}, [][]int{span(0, 12)}},
		{[]int{4, 6}, [][]int{span(0, 6), span(6, 12)}},
	}
	for _, c := range cases {
		if got := PiecesFromStarts(turns, c.starts); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %v, want %v", c.starts, got, c.want)
		}
	}
}

func TestPieceTextsKeepTheDocumentsOwnLines(t *testing.T) {
	var lines []string
	for i := range 12 {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		lines = append(lines, fmt.Sprintf(`{"role": %q, "content": "turn %d", "timestamp": "t%d"}`, role, i, i))
	}
	content := strings.Join(lines, "\n")
	ask := func(context.Context, string, Format) ([]int, error) { return []int{0, 6}, nil }
	pieces, err := PieceTexts(context.Background(), content, ask)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{strings.Join(lines[:6], "\n"), strings.Join(lines[6:], "\n")}; !reflect.DeepEqual(pieces, want) {
		t.Fatalf("got %q", pieces)
	}
	if prose, _ := PieceTexts(context.Background(), "plain prose", ask); !reflect.DeepEqual(prose, []string{"plain prose"}) {
		t.Fatalf("got %q", prose)
	}
}

func TestAConversationIsJSONLinesOrAJSONArrayOfTurns(t *testing.T) {
	a, b := `{"role": "user", "content": "hi"}`, `{"role": "assistant", "content": "hello"}`
	if !IsConversation(a + "\n" + b) {
		t.Fatal("JSON lines are a conversation")
	}
	if got := TurnLines("[" + a + ", " + b + "]"); !reflect.DeepEqual(got, []string{a, b}) {
		t.Fatalf("got %q", got)
	}
	for _, prose := range []string{"plain prose", "[1, 2]", "[]", `{"role": "user"}`, "[not json", ""} {
		if IsConversation(prose) {
			t.Errorf("%q is prose", prose)
		}
	}
}

func TestOnlyAConversationOnAScanBankIsKeptWhole(t *testing.T) {
	if !ReadsWholeDocument(Applies("scan", "concise", false), session(4)) ||
		ReadsWholeDocument(Applies("scan", "concise", false), "plain prose") ||
		ReadsWholeDocument(Applies("fixed", "concise", false), session(4)) {
		t.Fatal("only a conversation on a scan bank is kept whole")
	}
	if Applies("scan", "chunks", false) || Applies("scan", "concise", true) {
		t.Fatal("chunks mode and batch extraction keep fixed chunking")
	}
}

func TestALongSessionIsSplitInBoundedWindowsWithGlobalTurnIDs(t *testing.T) {
	n := OutlineWindowTurns*2 + 500
	turns := mustTurns(t, session(n))
	var mu sync.Mutex
	var prompts []string
	ask := func(_ context.Context, prompt string, _ Format) ([]int, error) {
		mu.Lock()
		prompts = append(prompts, prompt)
		mu.Unlock()
		rest := strings.SplitN(prompt, "\n#", 2)[1]
		first, err := strconv.Atoi(strings.SplitN(rest, " ", 2)[0])
		return []int{first + 10}, err
	}
	pieces, err := SplitPieces(context.Background(), turns, ask)
	if err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 3 {
		t.Fatalf("%d split calls", len(prompts))
	}
	for _, p := range prompts {
		if strings.Count(p, "\n#") > OutlineWindowTurns {
			t.Fatal("a window over the bound")
		}
	}
	var firsts []int
	total := 0
	for _, p := range pieces {
		firsts = append(firsts, p[0])
		total += len(p)
	}
	if !reflect.DeepEqual(firsts, []int{0, 10, 1000, 1010, 2000, 2010}) || total != n {
		t.Fatalf("pieces start at %v, %d turns", firsts, total)
	}
}

func TestASessionTooShortToSplitStillKeepsPiecesUnderTheCap(t *testing.T) {
	big := strings.Repeat("x", PieceCharCap/2+1)
	line := fmt.Sprintf(`{"role": "user", "content": %q}`, big)
	content := strings.Join([]string{line, line, line, line}, "\n")
	ask := func(context.Context, string, Format) ([]int, error) {
		t.Fatal("a session this short is not sent to the split call")
		return nil, nil
	}
	pieces, err := SplitPieces(context.Background(), mustTurns(t, content), ask)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]int{{0}, {1}, {2}, {3}}; !reflect.DeepEqual(pieces, want) {
		t.Fatalf("got %v", pieces)
	}
}

func jsonTurns(turns ...[2]string) string {
	var out []string
	for _, t := range turns {
		out = append(out, fmt.Sprintf(`{"role": %q, "content": %q}`, t[0], t[1]))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

func TestAnAppendIsShownTheEarlierTurnsItGoesBackToEvenWhenNotContiguous(t *testing.T) {
	earlier := [][2]string{{"user", "test_login_redirect is flaky in CI."}, {"assistant", "Freeze the clock with freezegun."}}
	for i := range 6 {
		earlier = append(earlier, [2]string{"user", fmt.Sprintf("migration detail %d", i)})
	}
	tail := [2]string{"user", "btw the earlier thing still fails with the clock frozen."}
	var seen []string
	ask := func(_ context.Context, prompt string, f Format) ([]int, error) {
		if f.Scope != "retain_scan_relate" || f.FormatName() != "Related" {
			t.Errorf("asked %s with %s", f.Scope, f.FormatName())
		}
		seen = append(seen, prompt)
		return []int{1, 0, 1, 99}, nil
	}
	got, err := RelatedContext(context.Background(), jsonTurns(append(earlier, tail)...), jsonTurns(tail), ask)
	if err != nil {
		t.Fatal(err)
	}
	want := relatedHeader + "\n#0 user: test_login_redirect is flaky in CI.\n#1 assistant: Freeze the clock with freezegun."
	if got != want {
		t.Fatalf("got %q", got)
	}
	before, after, _ := strings.Cut(seen[0], "NEW TURNS:")
	if !strings.Contains(after, "btw the earlier thing") || strings.Contains(before, "btw the earlier thing") {
		t.Fatalf("prompt %q", seen[0])
	}
}

func TestRelatedContextIsCappedAndEmptyWhenNothingIsPicked(t *testing.T) {
	earlier := jsonTurns([2]string{"user", strings.Repeat("x", 40)}, [2]string{"user", strings.Repeat("y", 40)})
	next := jsonTurns([2]string{"user", "and then?"})
	for _, c := range []struct {
		earlier string
		picks   []int
		want    string
	}{
		{earlier, []int{1, 0}, relatedHeader + "\n#1 user: " + strings.Repeat("y", 40)},
		{earlier, nil, ""},
		{"plain prose", []int{1, 0}, ""},
	} {
		got, err := relatedContext(context.Background(), c.earlier, next, 50,
			func(context.Context, string, Format) ([]int, error) { return c.picks, nil })
		if err != nil || got != c.want {
			t.Errorf("%v: got %q, %v", c.picks, got, err)
		}
	}
}
