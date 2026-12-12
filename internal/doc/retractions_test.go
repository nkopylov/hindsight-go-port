package doc

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func fact(id string) *pyjson.OrderedMap {
	return obj("id", id, "text", "a fact", "type", "observation", "context", nil)
}

func factIDs(xs []any) []string {
	out := []string{}
	for _, x := range xs {
		v, _ := x.(*pyjson.OrderedMap).Get("id")
		out = append(out, v.(string))
	}
	return out
}

func TestBasedOnFactIDs(t *testing.T) {
	all := obj("world", []any{fact("w1")}, "experience", []any{fact("e1")}, "observation", []any{fact("o1")},
		"mental-models", []any{fact("mm1")}, "directives", []any{fact("d1")})
	if got := BasedOnFactIDs(all); !reflect.DeepEqual(got, []string{"w1", "e1", "o1"}) {
		t.Errorf("memory-backed only: %v", got)
	}
	if got := BasedOnFactIDs(obj("mental-models", []any{fact("mm1")}, "directives", []any{fact("d1")})); len(got) != 0 {
		t.Errorf("non-memory types: %v", got)
	}
	if got := BasedOnFactIDs(obj("world", []any{fact("a"), fact("b"), fact("a")})); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("dedup: %v", got)
	}
	for _, bad := range []*pyjson.OrderedMap{nil, obj(), obj("world", nil), obj("world", []any{"not-a-dict"}), obj("world", []any{obj("no_id", int64(1))})} {
		if got := BasedOnFactIDs(bad); len(got) != 0 {
			t.Errorf("malformed %v: %v", bad, got)
		}
	}
}

func TestPartitionRetracted(t *testing.T) {
	gone := obj("id", "gone", "text", "the retired claim", "type", "observation", "context", nil)
	r := PartitionRetracted(obj("observation", []any{fact("live"), gone}, "mental-models", []any{fact("mm1")}), idset([]string{"live"}))
	if !reflect.DeepEqual(r.IDs(), idset([]string{"gone"})) || !r.Any() {
		t.Fatalf("ids %v any %v", r.IDs(), r.Any())
	}
	if v, _ := r.Facts[0].(*pyjson.OrderedMap).Get("text"); v != "the retired claim" {
		t.Errorf("text %v", v)
	}
	if PartitionRetracted(obj("observation", []any{fact("a"), fact("b")}), idset([]string{"a", "b"})).Any() {
		t.Error("all live is empty")
	}
	if !PartitionRetracted(obj("observation", []any{fact("a"), fact("b"), fact("c")}), nil).Unresolvable() {
		t.Error("nothing resolves")
	}
	partial := PartitionRetracted(obj("observation", []any{fact("a"), fact("b")}), idset([]string{"a"}))
	if partial.Unresolvable() || !reflect.DeepEqual(partial.IDs(), idset([]string{"b"})) {
		t.Error("partial loss")
	}
	intact := PartitionRetracted(obj("observation", []any{fact("a")}), idset([]string{"a"}))
	if intact.Unresolvable() || intact.Any() {
		t.Error("intact")
	}
}

func TestPruneBasedOn(t *testing.T) {
	p := PruneBasedOn(obj("observation", []any{fact("keep"), fact("drop")}, "mental-models", []any{fact("mm1")}), idset([]string{"drop"}))
	obs, _ := p.Get("observation")
	mms, _ := p.Get("mental-models")
	if !reflect.DeepEqual(factIDs(obs.([]any)), []string{"keep"}) || !reflect.DeepEqual(factIDs(mms.([]any)), []string{"mm1"}) {
		t.Errorf("pruned %v %v", obs, mms)
	}
}

const (
	idA = "11111111-1111-4111-8111-111111111111"
	idB = "22222222-2222-4222-8222-222222222222"
	idC = "33333333-3333-4333-8333-333333333333"
)

func TestDropInlineCitations(t *testing.T) {
	cases := [][2]string{
		{"Opens at 09:00. [" + idA + "]", "Opens at 09:00."},
		{"Opens at 09:00. [" + idA + ", " + idB + "]", "Opens at 09:00. [" + idB + "]"},
		{"Opens at 09:00. [" + idB + ", " + idA + ", " + idC + "]", "Opens at 09:00. [" + idB + ", " + idC + "]"},
		{"Opens at 09:00. [" + idA + "][" + idB + "]", "Opens at 09:00. [" + idB + "]"},
		{"- Opens at 09:00 [" + idA + "]\n- Closes at 17:00 [" + idB + "]", "- Opens at 09:00\n- Closes at 17:00 [" + idB + "]"},
		{"Opens at 09:00 (" + idA + ").", "Opens at 09:00."},
		{"Opens at 09:00 " + idA + ".", "Opens at 09:00."},
		{"Opens at 09:00 [[" + idA + "]].", "Opens at 09:00."},
		{"See [" + idA + "](/memories/" + idA + ").", "See."},
		{"See [the notes](/memories/" + idA + ").", "See the notes."},
		{idA + ", " + idB + " and more.", idB + " and more."},
		{"[" + idA + "] Opens at 09:00.", "Opens at 09:00."},
		{"Opens at 09:00 [" + idA + "; " + idB + "].", "Opens at 09:00 [" + idB + "]."},
		{"Opens at 09:00 (`" + idA + "`).", "Opens at 09:00."},
		{"- " + idA + "\n- Closes at 17:00", "- Closes at 17:00"},
		{"- Closes at 17:00\n- " + idA, "- Closes at 17:00"},
		{"- [" + idA + "] Opens at 09:00", "- Opens at 09:00"},
		{"1. " + idA + "\n2. Closes at 17:00", "2. Closes at 17:00"},
		{"> Opens at 09:00\n> " + idA, "> Opens at 09:00"},
		{"Note:\n" + idA + "\nEnd", "Note:\nEnd"},
		{"Opened in\n2024. " + idA, "Opened in\n2024."},
		{"Steps:\n1. Open the door\n2. " + idA, "Steps:\n1. Open the door"},
		{"1. Open the door\n2. " + idA + "\n3. Close it", "1. Open the door\n3. Close it"},
		{"Opens at 09:00 [" + strings.ToUpper(idA) + ", " + idA + ", " + idB + "].", "Opens at 09:00 [" + idB + "]."},
		{"Ticket " + idC + " [" + idC + "] calls foo() and [].", "Ticket " + idC + " [" + idC + "] calls foo() and []."},
		{"Build " + idA + "1 is not the id.", "Build " + idA + "1 is not the id."},
	}
	for _, c := range cases {
		d := SplitMarkdown("## Hours\n\n" + c[0] + "\n")
		got := DropInlineCitations(d, idset([]string{idA}))
		if b := got.Sections[0].Blocks[0]; b.Text != c[1] || b.ID != d.Sections[0].Blocks[0].ID {
			t.Errorf("%q:\n got %q (%s)\nwant %q", c[0], b.Text, b.ID, c[1])
		}
	}

	d := SplitMarkdown("## Hours\n\nOpens at 09:00.\n\n- " + idA + "\n")
	got := DropInlineCitations(d, idset([]string{idA}))
	if len(got.Sections[0].Blocks) != 1 || got.Sections[0].Blocks[0].Text != "Opens at 09:00." {
		t.Errorf("block of only the id: %+v", got.Sections[0].Blocks)
	}

	d = SplitMarkdown("## Hours\n\nOpens at 09:00. [" + idA + "]\n")
	if !reflect.DeepEqual(DropInlineCitations(d, nil), d) {
		t.Error("no ids is a no-op")
	}
	if RenderDocument(DropInlineCitations(d, idset([]string{idB}))) != RenderDocument(d) {
		t.Error("absent id changes nothing")
	}
}

func idset(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}
