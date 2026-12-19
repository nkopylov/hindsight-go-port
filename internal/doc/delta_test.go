package doc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func teamDoc() Document {
	return SplitMarkdown("# Team Overview\n\nQuick summary of the engineering team.\n\n## Members\n\n" +
		"- **Alice** — team lead.\n- **Bob** — senior engineer.\n\n## Cadence\n\nStandups happen daily at 9am.\n")
}

func blockOf(t *testing.T, d Document, section string, i int) string {
	t.Helper()
	s := d.SectionByID(section)
	if s == nil {
		t.Fatalf("no section %s", section)
	}
	return s.Blocks[i].ID
}

func sp(s string) *string { return &s }

func sectionIDs(d Document) []string {
	out := []string{}
	for _, s := range d.Sections {
		out = append(out, s.ID)
	}
	return out
}

func get1(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func appendOp(section, text string) Op {
	return Op{Kind: OpAppendBlock, SectionID: section, Text: text}
}

func addSection(heading string, blocks []string, after, newID *string) Op {
	return Op{Kind: OpAddSection, Heading: heading, Level: 2, Blocks: blocks, AfterSectionID: after, NewID: newID}
}

func TestApplyOperations(t *testing.T) {
	t.Run("zero ops returns identical document", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, nil)
		if !reflect.DeepEqual(out.Document, d) || len(out.Applied) != 0 || out.Changed() {
			t.Fatal(out)
		}
	})
	t.Run("original document is not mutated", func(t *testing.T) {
		d := teamDoc()
		before := RenderDocument(d)
		ApplyOperations(d, []Op{{Kind: OpRemoveSection, SectionID: "members"}})
		ApplyOperations(d, []Op{{Kind: OpRemoveBlock, SectionID: "members", BlockID: blockOf(t, d, "members", 0)}})
		ApplyOperations(d, []Op{{Kind: OpInsertBlock, SectionID: "members", Text: "x"}})
		if RenderDocument(d) != before {
			t.Fatal("mutated")
		}
	})
	t.Run("add sections sharing an anchor keep the order sent", func(t *testing.T) {
		members, tools := "members", "Tools"
		out := ApplyOperations(teamDoc(), []Op{addSection("Tools", []string{"x"}, &members, nil),
			addSection("Tools Detail", []string{"y"}, &tools, nil), addSection("Budget", []string{"z"}, &members, nil)})
		var ids []string
		for _, s := range out.Document.Sections {
			ids = append(ids, s.ID)
		}
		if !reflect.DeepEqual(ids, []string{"team-overview", "members", "tools", "tools-detail", "budget", "cadence"}) {
			t.Fatal(ids)
		}
	})
	t.Run("append block", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{appendOp("cadence", "Retro on Fridays.")})
		if get1(out.Applied[0], "op") != OpAppendBlock || !strings.Contains(RenderDocument(out.Document), "Retro on Fridays.") {
			t.Fatal(out)
		}
	})
	t.Run("append block assigns a unique id", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{appendOp("cadence", "New.")})
		seen := map[string]bool{}
		for _, s := range out.Document.Sections {
			for _, b := range s.Blocks {
				if seen[b.ID] {
					t.Fatal("duplicate", b.ID)
				}
				seen[b.ID] = true
			}
		}
	})
	t.Run("insert block after anchor", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{{Kind: OpInsertBlock, SectionID: "members", AfterBlockID: sp(blockOf(t, d, "members", 0)), Text: "Team is remote."}})
		if out.Document.SectionByID("members").Blocks[1].Text != "Team is remote." {
			t.Fatal(out.Document)
		}
	})
	t.Run("insert block at start", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{{Kind: OpInsertBlock, SectionID: "members", Text: "Roster:"}})
		if out.Document.SectionByID("members").Blocks[0].Text != "Roster:" {
			t.Fatal(out.Document)
		}
	})
	t.Run("replace block keeps id and position", func(t *testing.T) {
		d := teamDoc()
		id := blockOf(t, d, "cadence", 0)
		out := ApplyOperations(d, []Op{{Kind: OpReplaceBlock, SectionID: "cadence", BlockID: id, Text: "Standups at 10am."}})
		if b := out.Document.SectionByID("cadence").Blocks[0]; b.ID != id || b.Text != "Standups at 10am." {
			t.Fatal(b)
		}
	})
	t.Run("remove block", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{{Kind: OpRemoveBlock, SectionID: "cadence", BlockID: blockOf(t, d, "cadence", 0)}})
		if len(out.Document.SectionByID("cadence").Blocks) != 0 {
			t.Fatal(out.Document)
		}
	})
	t.Run("add section at end", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("Tools", []string{"- Linear\n- GitHub"}, nil, nil)})
		if out.Document.Sections[len(out.Document.Sections)-1].ID != "tools" || get1(out.Applied[0], "assigned_id") != "tools" {
			t.Fatal(out)
		}
	})
	t.Run("add section after another", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("Tools", []string{"x"}, sp("members"), nil)})
		if got := sectionIDs(out.Document); !reflect.DeepEqual(got, []string{"team-overview", "members", "tools", "cadence"}) {
			t.Fatal(got)
		}
	})
	t.Run("add section resolves existing heading anchor", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("Tools", []string{"x"}, sp("Team Overview"), nil)})
		if got := sectionIDs(out.Document); !reflect.DeepEqual(got, []string{"team-overview", "tools", "members", "cadence"}) {
			t.Fatal(got)
		}
	})
	t.Run("add section chains after heading created in same batch", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("Members", []string{"new group"}, nil, nil),
			addSection("Tools", []string{"x"}, sp("Members"), nil)})
		ids := sectionIDs(out.Document)
		if !reflect.DeepEqual(ids[len(ids)-2:], []string{"members-2", "tools"}) ||
			get1(out.Applied[0], "assigned_id") != "members-2" || get1(out.Applied[1], "assigned_id") != "tools" {
			t.Fatal(ids, out.Applied)
		}
	})
	t.Run("add section resolves heading of section with non-slug id", func(t *testing.T) {
		d := ApplyOperations(teamDoc(), []Op{addSection("Service A", []string{"a"}, nil, sp("svc-a"))}).Document
		out := ApplyOperations(d, []Op{addSection("Service B", []string{"b"}, sp("Service A"), nil)})
		ids := sectionIDs(out.Document)
		if !reflect.DeepEqual(ids[len(ids)-2:], []string{"svc-a", "service-b"}) || len(out.Skipped) != 0 {
			t.Fatal(ids, out.Skipped)
		}
	})
	t.Run("add section exact id beats same-batch heading", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("members", []string{"new group"}, nil, nil),
			addSection("Tools", []string{"x"}, sp("members"), nil)})
		if got := sectionIDs(out.Document); !reflect.DeepEqual(got, []string{"team-overview", "members", "tools", "cadence", "members-2"}) {
			t.Fatal(got)
		}
	})
	t.Run("add section disambiguates colliding id", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{addSection("Members", []string{"x"}, nil, nil)})
		if get1(out.Applied[0], "assigned_id") != "members-2" {
			t.Fatal(out.Applied)
		}
	})
	t.Run("remove section", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{{Kind: OpRemoveSection, SectionID: "members"}})
		if out.Document.SectionByID("members") != nil {
			t.Fatal(out.Document)
		}
	})
	t.Run("replace section blocks", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{{Kind: OpReplaceSectionBlocks, SectionID: "members", Blocks: []string{"- Only Alice now."}}})
		if b := out.Document.SectionByID("members").Blocks; len(b) != 1 || b[0].Text != "- Only Alice now." {
			t.Fatal(b)
		}
	})
	t.Run("rename section keeps id", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{{Kind: OpRenameSection, SectionID: "members", NewHeading: "The Team"}})
		if out.Document.SectionByID("members").Heading != "The Team" || !strings.Contains(RenderDocument(out.Document), "## The Team") {
			t.Fatal(out.Document)
		}
	})
	t.Run("multi-line block text survives an op", func(t *testing.T) {
		table := "| Name | Role |\n| --- | --- |\n| Alice | Lead |"
		out := ApplyOperations(teamDoc(), []Op{appendOp("members", table)})
		if !strings.Contains(RenderDocument(out.Document), table) {
			t.Fatal(out.Document)
		}
	})
}

func TestOperationsAreConservative(t *testing.T) {
	reason := func(out AppliedDelta) string { return get1(out.Skipped[0], "reason").(string) }
	t.Run("unknown section is skipped", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{appendOp("nope", "x")})
		if len(out.Applied) != 0 || !strings.Contains(reason(out), "unknown section_id") || !reflect.DeepEqual(out.Document, d) {
			t.Fatal(out)
		}
	})
	t.Run("unknown block is skipped", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{{Kind: OpReplaceBlock, SectionID: "cadence", BlockID: "bdeadbeef", Text: "x"}})
		if len(out.Applied) != 0 || !strings.Contains(reason(out), "unknown block_id") || !reflect.DeepEqual(out.Document, d) {
			t.Fatal(out)
		}
	})
	t.Run("block id from another section is skipped", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{{Kind: OpReplaceBlock, SectionID: "cadence", BlockID: blockOf(t, d, "members", 0), Text: "WRONG"}})
		if len(out.Applied) != 0 || !strings.Contains(reason(out), "belongs to section members") ||
			strings.Contains(RenderDocument(out.Document), "WRONG") || !reflect.DeepEqual(out.Document, d) {
			t.Fatal(out)
		}
	})
	t.Run("unknown insert anchor is skipped not appended", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{{Kind: OpInsertBlock, SectionID: "cadence", AfterBlockID: sp("bnope"), Text: "x"}})
		if len(out.Applied) != 0 || !reflect.DeepEqual(out.Document, d) {
			t.Fatal(out)
		}
	})
	t.Run("unknown after section is skipped", func(t *testing.T) {
		d := teamDoc()
		out := ApplyOperations(d, []Op{addSection("Tools", []string{"x"}, sp("nope"), nil)})
		if len(out.Applied) != 0 || !reflect.DeepEqual(out.Document, d) {
			t.Fatal(out)
		}
	})
	t.Run("empty block text is skipped", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{appendOp("cadence", "   ")})
		if len(out.Applied) != 0 || !strings.Contains(reason(out), "empty") {
			t.Fatal(out)
		}
	})
	t.Run("valid ops still apply when one is skipped", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{appendOp("nope", "dropped"), appendOp("cadence", "kept")})
		r := RenderDocument(out.Document)
		if len(out.Applied) != 1 || len(out.Skipped) != 1 || !strings.Contains(r, "kept") || strings.Contains(r, "dropped") {
			t.Fatal(out)
		}
	})
	t.Run("untouched sections are byte identical", func(t *testing.T) {
		d := teamDoc()
		before := RenderSection(d.Sections[1])
		out := ApplyOperations(d, []Op{appendOp("cadence", "Retro on Fridays.")})
		if RenderSection(out.Document.Sections[1]) != before {
			t.Fatal(out.Document)
		}
	})
	t.Run("untouched blocks are byte identical after a sibling edit", func(t *testing.T) {
		d := SplitMarkdown("## S\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\nA paragraph.\n")
		before := d.Sections[0].Blocks[0].Text
		out := ApplyOperations(d, []Op{{Kind: OpReplaceBlock, SectionID: "s", BlockID: d.Sections[0].Blocks[1].ID, Text: "Changed."}})
		if out.Document.Sections[0].Blocks[0].Text != before {
			t.Fatal(out.Document)
		}
	})
	t.Run("op summary omits block bodies", func(t *testing.T) {
		out := ApplyOperations(teamDoc(), []Op{appendOp("cadence", "a very long body")})
		if _, has := out.Applied[0].Get("text"); has || get1(out.Applied[0], "section_id") != "cadence" {
			t.Fatal(out.Applied)
		}
	})
}

func TestOrphanTableRowMerge(t *testing.T) {
	tableDoc := func() Document {
		return SplitMarkdown("## Ops\n\n| A | B |\n| --- | --- |\n| x | 1 |\n\nProse after.\n")
	}
	single := func() Document { return SplitMarkdown("## Ops\n\n| A | B |\n| --- | --- |\n| x | 1 |\n") }
	t.Run("appended row joins the table", func(t *testing.T) {
		r := RenderDocument(ApplyOperations(single(), []Op{appendOp("ops", "| y | 2 |")}).Document)
		if !strings.Contains(r, "| x | 1 |\n| y | 2 |") || strings.Contains(r, "\n\n| y | 2 |") {
			t.Fatal(r)
		}
	})
	t.Run("append after a trailing paragraph is not merged", func(t *testing.T) {
		if n := len(ApplyOperations(tableDoc(), []Op{appendOp("ops", "| y | 2 |")}).Document.Sections[0].Blocks); n != 3 {
			t.Fatal(n)
		}
	})
	t.Run("merge is recorded in the audit trail", func(t *testing.T) {
		d := single()
		out := ApplyOperations(d, []Op{appendOp("ops", "| y | 2 |")})
		if get1(out.Applied[0], "merged_into_block_id") != d.Sections[0].Blocks[0].ID || len(out.Document.Sections[0].Blocks) != 1 {
			t.Fatal(out)
		}
	})
	t.Run("inserted row joins the table it follows", func(t *testing.T) {
		d := tableDoc()
		out := ApplyOperations(d, []Op{{Kind: OpInsertBlock, SectionID: "ops", AfterBlockID: sp(d.Sections[0].Blocks[0].ID), Text: "| y | 2 |"}})
		bs := out.Document.Sections[0].Blocks
		if len(bs) != 2 || !strings.HasSuffix(bs[0].Text, "| y | 2 |") {
			t.Fatal(bs)
		}
	})
	t.Run("a real table is not merged", func(t *testing.T) {
		if n := len(ApplyOperations(tableDoc(), []Op{appendOp("ops", "| C | D |\n| --- | --- |\n| z | 3 |")}).Document.Sections[0].Blocks); n != 3 {
			t.Fatal(n)
		}
	})
	t.Run("prose is not merged", func(t *testing.T) {
		if n := len(ApplyOperations(tableDoc(), []Op{appendOp("ops", "Another paragraph.")}).Document.Sections[0].Blocks); n != 3 {
			t.Fatal(n)
		}
	})
	t.Run("row after a non-table block is kept as its own block", func(t *testing.T) {
		out := ApplyOperations(SplitMarkdown("## Ops\n\nJust prose.\n"), []Op{appendOp("ops", "| y | 2 |")})
		if _, has := out.Applied[0].Get("merged_into_block_id"); has || len(out.Document.Sections[0].Blocks) != 2 {
			t.Fatal(out)
		}
	})
	t.Run("row at the start of a section is kept", func(t *testing.T) {
		out := ApplyOperations(tableDoc(), []Op{{Kind: OpInsertBlock, SectionID: "ops", Text: "| y | 2 |"}})
		if out.Document.Sections[0].Blocks[0].Text != "| y | 2 |" {
			t.Fatal(out.Document)
		}
	})
}

func mustParse(t *testing.T, raw any) *OperationList {
	t.Helper()
	l, err := ParseDeltaOperationList(raw)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return l
}

func refused(t *testing.T, raw any) OperationsInvalidError {
	t.Helper()
	_, err := ParseDeltaOperationList(raw)
	var inv *OperationsInvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("got %v, want a refused list", err)
	}
	return *inv
}

func decoded(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseDeltaOperationList(t *testing.T) {
	t.Run("trailing brackets", func(t *testing.T) {
		l := mustParse(t, `{"operations":[{"op":"append_block","section_id":"members","text":"- knip ignore react-dom"}]}]}`)
		if len(l.Operations) != 1 || l.Operations[0].Kind != OpAppendBlock {
			t.Fatal(l)
		}
	})
	t.Run("backticks in path", func(t *testing.T) {
		op := mustParse(t, `{"operations":[{"op":"append_block","section_id":"conventions","text":"- hindsight-control-plane/knip.json"}]}`).Operations[0]
		if op.SectionID != "conventions" || op.Text != "- hindsight-control-plane/knip.json" {
			t.Fatal(op)
		}
	})
	t.Run("prose prefix", func(t *testing.T) {
		if l := mustParse(t, "Here is the update:\n{\"operations\": [{\"op\": \"append_block\", \"section_id\": \"x\", \"text\": \"ok\"}]}\nDone."); len(l.Operations) != 1 {
			t.Fatal(l)
		}
	})
	t.Run("multiline block text", func(t *testing.T) {
		op := mustParse(t, `{"operations": [{"op": "append_block", "section_id": "s", "text": "| a | b |\n| --- | --- |\n| 1 | 2 |"}]}`).Operations[0]
		if strings.Count(op.Text, "\n") != 2 {
			t.Fatal(op)
		}
	})
	t.Run("raw newline in block text", func(t *testing.T) {
		op := mustParse(t, "{\"operations\": [{\"op\": \"append_block\", \"section_id\": \"s\", \"text\": \"| a | b |\n| --- | --- |\n| 1 | 2 |\"}]}").Operations[0]
		if op.Text != "| a | b |\n| --- | --- |\n| 1 | 2 |" {
			t.Fatalf("%q", op.Text)
		}
	})
	t.Run("refuses the batch when one op is invalid", func(t *testing.T) {
		inv := refused(t, `{"operations": [{"op": "append_block", "section_id": "s", "text": "ok"}, `+
			`{"op": "replace_block", "section_id": "s", "text": "missing block_id"}, {"op": "append_block", "section_id": "s", "text": "also ok"}]}`)
		if len(inv.Rejected) != 1 || inv.Rejected[0].Index != 1 || !strings.Contains(inv.Rejected[0].Error, "block_id") ||
			inv.Msg != "1 of 3 delta operation(s) failed validation" {
			t.Fatal(inv)
		}
	})
	t.Run("rejects an unknown field", func(t *testing.T) {
		for _, raw := range []string{`{"operations": [{"op": "append_block", "section_id": "s", "block_id": null, "text": "ok"}]}`,
			`{"operations": [{"op": "replace_section_blocks", "section_id": "s", "blocks": ["k"], "note": "merged"}]}`} {
			if inv := refused(t, raw); !strings.Contains(inv.Rejected[0].Error, "Extra inputs are not permitted") {
				t.Fatal(inv)
			}
		}
	})
	t.Run("rejects v1 block payloads", func(t *testing.T) {
		refused(t, `{"operations": [{"op": "append_block", "section_id": "s", "block": {"type": "paragraph", "text": "old shape"}}]}`)
	})
	t.Run("add_section accepts id-bearing blocks", func(t *testing.T) {
		op := mustParse(t, `{"operations": [{"op": "add_section", "heading": "Tools", "blocks": [{"id": "b12a001", "text": "First paragraph."}, `+
			`{"id": "b12a002", "text": "Second paragraph."}]}]}`).Operations[0]
		if op.Kind != OpAddSection || !reflect.DeepEqual(op.Blocks, []string{"First paragraph.", "Second paragraph."}) {
			t.Fatal(op)
		}
	})
	t.Run("replace_section_blocks accepts id-bearing blocks", func(t *testing.T) {
		op := mustParse(t, `{"operations": [{"op": "replace_section_blocks", "section_id": "members", "blocks": [{"id": "b1", "text": "- Only Alice now."}]}]}`).Operations[0]
		if !reflect.DeepEqual(op.Blocks, []string{"- Only Alice now."}) {
			t.Fatal(op)
		}
	})
	t.Run("blocks coercion accepts a mix of both spellings", func(t *testing.T) {
		op := mustParse(t, `{"operations": [{"op": "add_section", "heading": "Tools", "blocks": ["plain string", {"id": "b1", "text": "object form"}]}]}`).Operations[0]
		if !reflect.DeepEqual(op.Blocks, []string{"plain string", "object form"}) {
			t.Fatal(op)
		}
	})
	t.Run("blocks coercion ignores a model-supplied id", func(t *testing.T) {
		d := NewDocument([]Section{{ID: "members", Heading: "Members", Level: 2, Blocks: []Block{{ID: "b1", Text: "- Alice"}}}})
		out := ApplyOperations(d, mustParse(t, `{"operations": [{"op": "add_section", "heading": "Tools", "blocks": [{"id": "b1", "text": "- Linear"}]}]}`).Operations)
		b := out.Document.SectionByID("tools").Blocks[0]
		if len(out.Applied) != 1 || b.Text != "- Linear" || b.ID == "b1" {
			t.Fatal(out)
		}
	})
	t.Run("blocks coercion leaves unrecognised entries to fail validation", func(t *testing.T) {
		refused(t, `{"operations": [{"op": "add_section", "heading": "Tools", "blocks": [{"id": "b1", "kind": "paragraph"}]}]}`)
	})
	t.Run("blocks coercion does not touch non-block text fields", func(t *testing.T) {
		refused(t, `{"operations": [{"op": "append_block", "section_id": "s", "text": {"id": "b1", "text": "nope"}}]}`)
	})
	t.Run("blank reply is refused", func(t *testing.T) {
		for _, raw := range []any{nil, "", "   \n", pyjson.NewOrderedMap(), "{}"} {
			_, err := ParseDeltaOperationList(raw)
			var pe *pyval.Exception
			if !errors.As(err, &pe) || pe.Class != "ValueError" {
				t.Fatalf("%#v: got %v, want a ValueError", raw, err)
			}
		}
	})
	t.Run("empty operations is a no-op", func(t *testing.T) {
		if len(mustParse(t, `{"operations": []}`).Operations) != 0 || len(mustParse(t, obj("operations", []any{})).Operations) != 0 {
			t.Fatal("not empty")
		}
	})
	t.Run("all invalid raises", func(t *testing.T) {
		refused(t, `{"operations": [{"op": "replace_block", "section_id": "s", "text": "missing block_id a"}, `+
			`{"op": "replace_block", "section_id": "s", "text": "missing block_id b"}]}`)
		refused(t, decoded(t, `{"operations": [{"op": "replace_block", "section_id": "s", "text": "no block_id"}]}`))
	})
	t.Run("validated list is returned as is", func(t *testing.T) {
		l := &OperationList{Operations: []Op{appendOp("s", "- a")}}
		if mustParse(t, l) != l {
			t.Fatal("copied")
		}
	})
	t.Run("top-level array", func(t *testing.T) {
		op := mustParse(t, `[{"op": "append_block", "section_id": "x", "text": "hi"}]`).Operations[0]
		if op.Kind != OpAppendBlock || op.SectionID != "x" || op.Text != "hi" {
			t.Fatal(op)
		}
	})
	t.Run("top-level array is refused the same way", func(t *testing.T) {
		refused(t, `[{"op": "append_block", "section_id": "s", "text": "ok"}, {"op": "replace_block", "section_id": "s", "text": "missing block_id"}]`)
		refused(t, `[{"op": "append_block", "section_id": "s", "block": {"type": "paragraph", "text": "old shape"}}]`)
	})
	t.Run("parsed top-level array", func(t *testing.T) {
		if op := mustParse(t, decoded(t, `[{"op": "append_block", "section_id": "s", "text": "ok"}]`)).Operations[0]; op.SectionID != "s" {
			t.Fatal(op)
		}
		refused(t, decoded(t, `[{"op": "append_block", "section_id": "s", "block_id": null, "text": "ok"}]`))
	})
	t.Run("other parsed types raise TypeError", func(t *testing.T) {
		_, err := ParseDeltaOperationList(int64(42))
		var pe *pyval.Exception
		if !errors.As(err, &pe) || pe.Class != "TypeError" || pe.Msg != "delta reply must be text, an object or an array, got int" {
			t.Fatal(err)
		}
	})
	t.Run("an op spilled beside the array is refused", func(t *testing.T) {
		_, err := ParseDeltaOperationList(`{"operations": [{"op": "append_block", "section_id": "s", "text": "kept"}], "op": "append_block", "section_id": "s", "text": "dropped"}`)
		var pe *pyval.Exception
		if !errors.As(err, &pe) || pe.Class != "ValueError" || !strings.Contains(pe.Msg, "['op', 'section_id', 'text'] beside operations") {
			t.Fatal(err)
		}
	})
}

func TestOperationErrors(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{`5`, []string{"(operation): Input should be a valid dictionary or object to extract fields from"}},
		{`{}`, []string{"(operation): Unable to extract tag using discriminator 'op'"}},
		{`{"op": ["a"]}`, []string{"(operation): Input tag '['a']' found using 'op' does not match any of the expected tags: 'append_block', " +
			"'insert_block', 'replace_block', 'remove_block', 'add_section', 'remove_section', 'replace_section_blocks', 'rename_section'"}},
		{`{"zz": 1, "op": "append_block", "section_id": 1, "text": null, "aa": 2}`, []string{"append_block.section_id: Input should be a valid string",
			"append_block.text: Input should be a valid string", "append_block.zz: Extra inputs are not permitted", "append_block.aa: Extra inputs are not permitted"}},
		{`{"op": "add_section", "heading": "h", "level": "3_0"}`, []string{"add_section.level: Input should be less than or equal to 6"}},
		{`{"op": "add_section", "heading": "h", "level": "3."}`, []string{"add_section.level: " + msgIntParsing}},
		{`{"op": "add_section", "heading": "h", "level": 1e300}`, []string{"add_section.level: " + msgIntSize}},
		{`{"op": "add_section", "heading": "h", "level": "0-3"}`, []string{"add_section.level: Input should be greater than or equal to 1"}},
		{`{"op": "add_section", "heading": "h", "level": 2.5, "blocks": [1, {"text": 2}, "ok"]}`, []string{"add_section.level: " + msgIntFloat,
			"add_section.blocks.0: Input should be a valid string", "add_section.blocks.1: Input should be a valid string"}},
	}
	for _, c := range cases {
		_, errs := ParseOperation(decoded(t, c.raw))
		if !reflect.DeepEqual(errs, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.raw, errs, c.want)
		}
	}
	for _, ok := range []string{`{"op": "add_section", "heading": "h", "level": " 3 "}`, `{"op": "add_section", "heading": "h", "level": "0__3"}`,
		`{"op": "add_section", "heading": "h", "level": true}`, `{"op": "add_section", "heading": "h", "level": 3.0}`} {
		if _, errs := ParseOperation(decoded(t, ok)); errs != nil {
			t.Errorf("%s: %q", ok, errs)
		}
	}
}

type scriptedLLM struct {
	replies []any
	calls   [][]llm.Message
	reqs    []llm.Request
}

func (s *scriptedLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	s.calls = append(s.calls, r.Messages)
	s.reqs = append(s.reqs, r)
	if len(s.calls) > len(s.replies) {
		return llm.Result{}, errCaptured
	}
	reply := s.replies[len(s.calls)-1]
	if err, ok := reply.(error); ok {
		return llm.Result{}, err
	}
	return llm.Result{Content: reply}, nil
}

var errCaptured = errors.New("captured")

const (
	goodReply  = `{"operations": [{"op": "append_block", "section_id": "s", "text": "ok"}]}`
	strayReply = `{"operations": [{"op": "append_block", "section_id": "s", "block_id": null, "text": "ok"}]}`
)

func request(s *scriptedLLM, d *Document) (*OperationList, error) {
	return RequestDeltaOperations(context.Background(), s, DeltaRequest{SystemPrompt: "sys", UserPrompt: "usr", Scope: "test", Document: d})
}

func TestRequestDeltaOperations(t *testing.T) {
	prefs := NewDocument([]Section{{ID: "prefs", Heading: "Preferences", Level: 2, Blocks: []Block{{ID: "b1", Text: "x"}}}})
	twoBlocks := NewDocument([]Section{{ID: "prefs", Heading: "Preferences", Level: 2,
		Blocks: []Block{{ID: "b1a2b3c4d", Text: "Uses tabs."}, {ID: "b9f8e7d6c", Text: "Likes Go."}}}})
	const unknownSection = `{"operations": [{"op": "append_block", "section_id": "gone", "text": "ok"}]}`
	const knownSection = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "ok"}]}`
	const oneTypo = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "new"},` +
		`{"op": "replace_block", "section_id": "prefs", "block_id": "b1a2b3c4", "text": "Uses spaces."}]}`
	const typoFixed = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "new"},` +
		`{"op": "replace_block", "section_id": "prefs", "block_id": "b1a2b3c4d", "text": "Uses spaces."}]}`
	tooLong := &llm.OutputTooLongError{Msg: "reply hit the output cap"}

	t.Run("clean reply in one call", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{goodReply}}
		if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || len(s.calls) != 1 {
			t.Fatal(l, err)
		}
	})
	t.Run("schema on every ask", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{strayReply, goodReply}}
		if _, err := request(s, nil); err != nil {
			t.Fatal(err)
		}
		for _, r := range s.reqs {
			if r.ResponseFormat == nil || r.ResponseFormat.FormatName() != "DeltaOperationList" || !r.SkipValidation || r.StrictSchema == nil {
				t.Fatalf("%+v", r)
			}
		}
	})
	t.Run("asks again with the errors", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{strayReply, goodReply}}
		l, err := request(s, nil)
		if err != nil || len(l.Operations) != 1 || len(s.calls) != 2 {
			t.Fatal(l, err)
		}
		retry := s.calls[1]
		roles := []string{}
		for _, m := range retry {
			roles = append(roles, m.Role)
		}
		if !reflect.DeepEqual(roles, []string{"system", "user", "assistant", "user"}) || !reflect.DeepEqual(retry[:2], s.calls[0]) ||
			retry[2].Content != strayReply || !strings.Contains(retry[3].Content, "index 0") || !strings.Contains(retry[3].Content, "block_id") {
			t.Fatal(retry)
		}
	})
	t.Run("gives up after one retry", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{strayReply, strayReply}}
		_, err := request(s, nil)
		var inv *OperationsInvalidError
		if !errors.As(err, &inv) || len(s.calls) != 2 {
			t.Fatal(err)
		}
	})
	t.Run("retries unparseable json", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{"I cannot do that.", goodReply}}
		if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || len(s.calls) != 2 {
			t.Fatal(l, err)
		}
	})
	t.Run("asks again after a blank reply", func(t *testing.T) {
		for _, blank := range []any{nil, "   ", pyjson.NewOrderedMap()} {
			s := &scriptedLLM{replies: []any{blank, goodReply}}
			if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || len(s.calls) != 2 {
				t.Fatal(blank, l, err)
			}
			s = &scriptedLLM{replies: []any{blank, blank}}
			var pe *pyval.Exception
			if _, err := request(s, nil); !errors.As(err, &pe) || pe.Class != "ValueError" || len(s.calls) != 2 {
				t.Fatal(blank, err)
			}
		}
	})
	t.Run("asks again when an op spills beside the array", func(t *testing.T) {
		spilled := `{"operations": [{"op": "append_block", "section_id": "s", "text": "kept"}], "op": "append_block", "section_id": "s", "text": "dropped"}`
		s := &scriptedLLM{replies: []any{spilled, goodReply}}
		if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || !strings.Contains(s.calls[1][3].Content, "['op', 'section_id', 'text']") {
			t.Fatal(l, err)
		}
	})
	t.Run("asks again when no op reaches the document", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{unknownSection, knownSection}}
		l, err := request(s, &prefs)
		if err != nil || l.Operations[0].SectionID != "prefs" || len(s.calls) != 2 {
			t.Fatal(l, err)
		}
		c := s.calls[1][3].Content
		if !strings.Contains(c, "unknown section_id: gone") || !strings.Contains(c, "- prefs: Preferences") {
			t.Fatal(c)
		}
	})
	t.Run("leaves unreachable ops alone without a document", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{unknownSection}}
		if _, err := request(s, nil); err != nil || len(s.calls) != 1 {
			t.Fatal(err)
		}
	})
	t.Run("asks again when one block id is mistyped", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{oneTypo, typoFixed}}
		l, err := request(s, &twoBlocks)
		if err != nil || len(s.calls) != 2 {
			t.Fatal(err)
		}
		c := s.calls[1][3].Content
		if !strings.Contains(c, "unknown block_id: b1a2b3c4") || !strings.Contains(c, "- b1a2b3c4d: 'Uses tabs.'") {
			t.Fatal(c)
		}
		out := ApplyOperations(twoBlocks, l.Operations)
		if len(out.Skipped) != 0 || out.Document.SectionByID("prefs").Blocks[0].Text != "Uses spaces." {
			t.Fatal(out)
		}
	})
	t.Run("keeps a partial reply when the retry still misses", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{oneTypo, oneTypo}}
		if l, err := request(s, &twoBlocks); err != nil || len(s.calls) != 2 || len(l.Operations) != 2 {
			t.Fatal(l, err)
		}
	})
	t.Run("does not retry an op skipped for its content", func(t *testing.T) {
		empty := `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "new"},` +
			`{"op": "replace_block", "section_id": "prefs", "block_id": "b1a2b3c4d", "text": "  "}]}`
		s := &scriptedLLM{replies: []any{empty}}
		if _, err := request(s, &twoBlocks); err != nil || len(s.calls) != 1 {
			t.Fatal(err)
		}
	})
	t.Run("replays a parsed reply as text", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{decoded(t, strayReply), decoded(t, goodReply)}}
		if _, err := request(s, nil); err != nil || len(s.calls) != 2 {
			t.Fatal(err)
		}
		if s.calls[1][2].Role != "assistant" || s.calls[1][2].Content != strayReply {
			t.Fatalf("%q", s.calls[1][2].Content)
		}
	})
	t.Run("delivers the retry to a strict provider", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{decoded(t, strayReply), decoded(t, goodReply)}}
		l, err := request(s, nil)
		if err != nil || len(s.calls) != 2 || l.Operations[0].SectionID != "s" {
			t.Fatal(l, err)
		}
	})
	t.Run("replays a validated reply as text", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{&OperationList{Operations: []Op{appendOp("gone", "ok")}}, knownSection}}
		l, err := request(s, &prefs)
		if err != nil || len(s.calls) != 2 || l.Operations[0].SectionID != "prefs" ||
			s.calls[1][2].Content != `{"operations":[{"op":"append_block","section_id":"gone","text":"ok"}]}` {
			t.Fatal(l, err, s.calls)
		}
	})
	t.Run("asks again after a refused parsed array", func(t *testing.T) {
		stray := get1(decoded(t, strayReply).(*pyjson.OrderedMap), "operations")
		good := get1(decoded(t, goodReply).(*pyjson.OrderedMap), "operations")
		s := &scriptedLLM{replies: []any{stray, good}}
		l, err := request(s, nil)
		if err != nil || len(s.calls) != 2 || l.Operations[0].SectionID != "s" ||
			s.calls[1][2].Content != `[{"op": "append_block", "section_id": "s", "block_id": null, "text": "ok"}]` {
			t.Fatal(l, err)
		}
	})
	t.Run("tells a guessed new section id to use the heading", func(t *testing.T) {
		guessed := `{"operations": [{"op": "add_section", "heading": "Who's On Call", "blocks": ["a"], "after_section_id": "prefs"},` +
			`{"op": "add_section", "heading": "Rollback", "blocks": ["b"], "after_section_id": "whos-on-call"}]}`
		heading := `{"operations": [{"op": "add_section", "heading": "Who's On Call", "blocks": ["a"], "after_section_id": "prefs"},` +
			`{"op": "add_section", "heading": "Rollback", "blocks": ["b"], "after_section_id": "Who's On Call"}]}`
		s := &scriptedLLM{replies: []any{guessed, heading}}
		l, err := request(s, &prefs)
		if err != nil || len(s.calls) != 2 || !strings.Contains(s.calls[1][3].Content, "its heading exactly as you wrote it") {
			t.Fatal(err)
		}
		out := ApplyOperations(prefs, l.Operations)
		headings := []string{}
		for _, sec := range out.Document.Sections {
			headings = append(headings, sec.Heading)
		}
		if len(out.Skipped) != 0 || !reflect.DeepEqual(headings, []string{"Preferences", "Who's On Call", "Rollback"}) {
			t.Fatal(out)
		}
	})
	t.Run("samples once more when a reply runs to the cap", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{tooLong, goodReply}}
		if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || !reflect.DeepEqual(s.calls[0], s.calls[1]) {
			t.Fatal(l, err)
		}
	})
	t.Run("resamples the correction turn too", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{strayReply, tooLong, goodReply}}
		if l, err := request(s, nil); err != nil || len(l.Operations) != 1 || len(s.calls) != 3 || !reflect.DeepEqual(s.calls[1], s.calls[2]) {
			t.Fatal(l, err)
		}
	})
	t.Run("raises when the resample runs away too", func(t *testing.T) {
		s := &scriptedLLM{replies: []any{tooLong, tooLong}}
		_, err := request(s, nil)
		var tl *llm.OutputTooLongError
		if !errors.As(err, &tl) || len(s.calls) != 2 {
			t.Fatal(err)
		}
	})
}

// TestGoldenDeltaCorrection renders the second request of every delta.correction and
// delta.unreachable_correction case and compares it with its golden.
func TestGoldenDeltaCorrection(t *testing.T) {
	const dir = "../../testdata/prompts"
	f, err := os.Open(filepath.Join(dir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	n := 0
	for sc.Scan() {
		c := decoded(t, sc.Text()).(*pyjson.OrderedMap)
		builder := get1(c, "builder").(string)
		if builder != "delta.correction" && builder != "delta.unreachable_correction" {
			continue
		}
		n++
		id := get1(c, "id").(string)
		a := get1(c, "args").(*pyjson.OrderedMap)
		want, err := os.ReadFile(filepath.Join(dir, "golden", id+".out"))
		if err != nil {
			t.Fatal(err)
		}
		t.Run(id, func(t *testing.T) {
			var dp *Document
			if v, ok := a.Get("document"); ok && v != nil {
				d, err := ValidateDocument(v)
				if err != nil {
					t.Fatal(err)
				}
				dp = &d
			}
			s := &scriptedLLM{replies: []any{get1(a, "first_reply")}}
			_, err := RequestDeltaOperations(context.Background(), s, DeltaRequest{SystemPrompt: get1(a, "system_prompt").(string),
				UserPrompt: get1(a, "user_prompt").(string), Scope: "mental_model_delta_ops", Document: dp})
			if !errors.Is(err, errCaptured) || len(s.calls) != 2 {
				t.Fatalf("no second call: %v", err)
			}
			list := []any{}
			for _, m := range s.calls[1] {
				list = append(list, map[string]any{"role": m.Role, "content": m.Content})
			}
			got, err := jcs.Marshal(list)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("mismatch\n got %s\nwant %s", got, want)
			}
		})
	}
	if n != 13 {
		t.Fatalf("%d delta correction cases, want 13", n)
	}
}
