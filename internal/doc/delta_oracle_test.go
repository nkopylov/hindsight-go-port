//go:build oracle

package doc

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	deltaBodies = []string{"", "   ", "\x1c", "| a | b |", "| 1 | 2 |\n| 3 | 4 |", "### Sub\n\nx", "| C | D |\n| --- | --- |\n| z | 3 |",
		"|---|---|", "  | x |\r\n| y |", "| a |\n|:--|", "|-|", "| a | b |\n| -- |", "- **Alice** — lead", "Ж Z", "# Top\ntext",
		"para\n\n## Second\n\nmore", "```\n# fenced\n```", " \t| row |  ",
		"| a |\n| x -- y |", "| a |\n|-- x|", "| a |\n:|--|", "| a |\n||--|", "| a |\n \u3000|: --- :|\x1c", "| a |\n|--\u200b|", "| y | 2 |"}
	deltaLevels = []any{int64(1), int64(2), int64(3), int64(6), int64(0), int64(7), int64(9), int64(-1), "2", " 3 ", "3.0", "3.", "3.00",
		"1_0", "0_3", "0-3", "+3", "-0", "03", "0__3", "1__0", "_1", "3_", "+-3", "--1", "-+1", "+0", "0.0", "00.0", "0_", "0_.0",
		" 3", "\x1c3", "3 ", "١", "３", "", " ", "inf", "nan", "1e1", "0x3", true, false, 2.0, 2.5, math.Copysign(0, -1), 6.0000001, 1e300, -1e300,
		9.2e18, 9.3e18, -9.3e18, nil, []any{}, pyjson.NewOrderedMap(), []any{int64(1)}, bigTen(30), new(big.Int).Neg(bigTen(30)),
		strings.Repeat("1", 4300), strings.Repeat("1", 4301), " " + strings.Repeat("1", 4301), "-" + strings.Repeat("2", 4301),
		strings.Repeat("0", 4400) + "3", strings.Repeat("0", 19) + "_3", strings.Repeat("0", 20) + "3.", "00000000000000000003_",
		"0000000000000000000__3", "+000000000000000000_3", "4.000000000000000000000"}
)

func secRef(r *rand.Rand, d Document) string {
	refs := []string{"missing", "", "Overview", "overview", "preamble"}
	for _, s := range d.Sections {
		refs = append(refs, s.ID, s.ID, s.Heading, SlugifyHeading(s.Heading))
	}
	return pick(r, refs)
}

func blkRef(r *rand.Rand, d Document) string {
	refs := []string{"b00000000", "", "unknown"}
	for _, s := range d.Sections {
		for _, b := range s.Blocks {
			refs = append(refs, b.ID, b.ID, b.ID)
		}
	}
	return pick(r, refs)
}

func deltaBody(r *rand.Rand) string {
	switch r.IntN(4) {
	case 0:
		return phrase(r, 0, 6)
	case 1:
		return genMD(r, 5)
	}
	return pick(r, deltaBodies)
}

func deltaBlocks(r *rand.Rand, junk bool) any {
	if junk && r.IntN(10) == 0 {
		return pick(r, []any{"abc", nil, int64(3), obj("a", int64(1))})
	}
	list := []any{}
	for range r.IntN(4) {
		switch r.IntN(8) {
		case 0:
			list = append(list, obj("id", "b1", "text", deltaBody(r)))
		case 1:
			if junk {
				list = append(list, pick(r, []any{int64(5), nil, obj("id", "b1"), obj("text", int64(2)), obj("text", "t", "x", int64(1))}))
				continue
			}
			fallthrough
		default:
			list = append(list, deltaBody(r))
		}
	}
	return list
}

// genDeltaOp is a raw operation; with junk it may break the schema in every way a reply can.
func genDeltaOp(r *rand.Rand, d Document, junk bool) any {
	if junk && r.IntN(30) == 0 {
		return jvalue(r)
	}
	kinds := append([]string{}, OpKinds...)
	if junk {
		kinds = append(kinds, "bogus_op")
	}
	kind := pick(r, kinds)
	m := pyjson.NewOrderedMap()
	if junk && r.IntN(25) == 0 {
		m.Set("op", pick(r, []any{nil, int64(5), true, 1.5, []any{"a"}, "Append_block", obj("a", int64(1)), 1e300}))
	} else {
		m.Set("op", kind)
	}
	if junk && r.IntN(40) == 0 {
		m = without(m, "op")
	}
	has := func(ks ...string) bool { return contains(ks, kind) }
	if has(OpAppendBlock, OpInsertBlock, OpReplaceBlock, OpRemoveBlock, OpRemoveSection, OpReplaceSectionBlocks, OpRenameSection) {
		m.Set("section_id", secRef(r, d))
	}
	if has(OpReplaceBlock, OpRemoveBlock) {
		m.Set("block_id", blkRef(r, d))
	}
	if has(OpInsertBlock) && r.IntN(5) != 0 {
		if r.IntN(3) == 0 {
			m.Set("after_block_id", nil)
		} else {
			m.Set("after_block_id", blkRef(r, d))
		}
	}
	if has(OpAppendBlock, OpInsertBlock, OpReplaceBlock) {
		m.Set("text", deltaBody(r))
	}
	if has(OpAddSection) {
		m.Set("heading", pick(r, []string{phrase(r, 1, 3), "History", "", "Overview", "members", "Members", "## Inner"}))
		if r.IntN(5) < 3 {
			lv := pick(r, deltaLevels)
			if !junk {
				lv = pick(r, []any{int64(1), int64(2), int64(3), int64(6), "2", " 4 ", "5.0", true, 3.0, "0_2", "+1"})
			}
			m.Set("level", lv)
		}
		if r.IntN(4) != 0 {
			m.Set("blocks", deltaBlocks(r, junk))
		}
		if r.IntN(5) < 3 {
			if r.IntN(4) == 0 {
				m.Set("after_section_id", nil)
			} else {
				m.Set("after_section_id", pick(r, []string{secRef(r, d), "History", "Members", "new-sec"}))
			}
		}
		if r.IntN(10) < 3 {
			m.Set("new_id", pick(r, []any{nil, "new-sec", "overview", "", "History"}))
		}
	}
	if has(OpReplaceSectionBlocks) {
		m.Set("blocks", deltaBlocks(r, junk))
	}
	if has(OpRenameSection) {
		m.Set("new_heading", pick(r, []string{phrase(r, 1, 3), "", "## Renamed"}))
	}
	if !junk {
		return m
	}
	if r.IntN(10) == 0 && m.Len() > 1 {
		keys := m.Keys()
		m.Set(pick(r, keys[1:]), jvalue(r))
	}
	if r.IntN(12) == 0 {
		m.Set(pick(r, []string{"explanation", "block_id", "id", "zz", "aa", "reason"}), pick(r, []any{nil, "x", int64(1)}))
	}
	if r.IntN(20) == 0 && m.Len() > 1 {
		keys := m.Keys()
		m = without(m, pick(r, keys[1:]))
	}
	return m
}

func without(m *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if k != key {
			out.Set(k, v)
		}
	}
	return out
}

func genDeltaDoc(r *rand.Rand) Document {
	if r.IntN(2) == 0 {
		return CanonicalDocument(genMD(r, 14)).Structure
	}
	return genDoc(r)
}

func genDeltaRaw(r *rand.Rand, d Document) any {
	ops := []any{}
	for range r.IntN(5) {
		ops = append(ops, genDeltaOp(r, d, r.IntN(3) == 0))
	}
	switch r.IntN(14) {
	case 0:
		return ops
	case 1:
		m := obj("operations", ops)
		if r.IntN(2) == 0 {
			m.Set(pick(r, []string{"op", "section_id", "Ж", "a b", "'q'", "text"}), "x")
			if r.IntN(2) == 0 {
				m.Set("block_id", int64(1))
			}
		}
		return m
	case 2:
		return pick(r, []any{nil, int64(5), true, 1.5, "", "   ", "\x1c ", bigTen(20)})
	case 3:
		return pick(r, []any{pyjson.NewOrderedMap(), obj("ops", []any{}), obj("operations", "x"), obj("operations", nil),
			obj("operations", obj("a", int64(1))), obj("operations", int64(3))})
	}
	var v any = obj("operations", ops)
	switch r.IntN(10) {
	case 0:
		v = ops
	case 1:
		v = pick(r, []any{obj("operations", "x"), obj("ops", []any{}), int64(5), "str", []any{}, obj("operations", ops, "op", "x")})
	}
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: r.IntN(2) == 0})
	if err != nil {
		panic(err)
	}
	switch r.IntN(14) {
	case 0:
		return "Here you go:\n```json\n" + s + "\n```\ntrailing {junk}"
	case 1:
		return pyfmt.Slice(s, 0, r.IntN(pyfmt.Len(s)+1))
	case 2:
		return "prefix " + s + " suffix }"
	case 3:
		return "```json\n" + s + "\n```"
	case 4:
		return pick(r, []string{"not json at all", "{not json", "I cannot do that.", "[1, 2", "{}", "[]", "null", "{\"operations\": [}",
			"{'operations': []}", "{\"operations\": [],}", "\x1c{\"operations\": []} ", "{\"operations\": [{\"op\": \"add_section\", \"heading\": \"h\", \"level\": NaN}]}",
			"{\"operations\": [{\"op\": \"add_section\", \"heading\": \"h\", \"level\": " + strings.Repeat("7", 4301) + "}]}",
			"{\"operations\": [{\"op\": \"add_section\", \"heading\": \"h\", \"level\": -Infinity}]}", "{\"a\": 1} {\"operations\": []}",
			"x { \"operations\": [ ] } y", "{\"operations\": [{\"op\": \"append_block\", \"section_id\": \"s\", \"text\": \"a\nb\"}]}"})
	case 5:
		return strings.ReplaceAll(s, `\n`, "\n")
	case 6:
		return strings.Replace(s, "]", "],", 1)
	case 7:
		return s + "]}"
	}
	return s
}

func asPy(err error) error {
	var inv *OperationsInvalidError
	var de *pyjson.DecodeError
	var je *pyjson.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &inv):
		return &pyval.Exception{Class: "DeltaOperationsInvalidError", Msg: inv.Msg}
	case errors.As(err, &de):
		return &pyval.Exception{Class: "JSONDecodeError", Msg: de.Error()}
	case errors.As(err, &je):
		return &pyval.Exception{Class: je.Class, Msg: je.Msg}
	}
	return err
}

// f64Wrap writes non-finite floats the way the oracle returns them.
func f64Wrap(v any) any {
	switch x := v.(type) {
	case float64:
		switch {
		case math.IsNaN(x):
			return obj("$f64", "7ff8000000000000")
		case math.IsInf(x, 0):
			return obj("$f64", fmt.Sprintf("%016x", math.Float64bits(x)))
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = f64Wrap(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, f64Wrap(e))
		}
		return out
	}
	return v
}

func opDumps(l *OperationList) []any {
	out := make([]any, len(l.Operations))
	for i, op := range l.Operations {
		out[i] = op.ModelDump()
	}
	return out
}

func genSkipped(r *rand.Rand, d Document) []*pyjson.OrderedMap {
	out := []*pyjson.OrderedMap{}
	for range r.IntN(5) {
		e := genDeltaOp(r, d, false).(*pyjson.OrderedMap)
		e = without(without(e, "text"), "blocks")
		switch r.IntN(12) {
		case 0:
		case 1:
			e.Set("reason", nil)
		default:
			e.Set("reason", pick(r, []string{"unknown section_id: x", "unknown block_id: b1", "block_id b1 belongs to section a, not b",
				"block text is empty", "unknown after_section_id: Ж"}))
		}
		if r.IntN(10) == 0 {
			e.Set("section_id", nil)
		}
		out = append(out, e)
	}
	return out
}

func TestOracleDelta(t *testing.T) {
	targets := []struct {
		name, fn string
		gen      func(r *rand.Rand) ocase
	}{
		{"ParseDelta", "doc.parse_delta_operation_list", func(r *rand.Rand) ocase {
			raw0 := genDeltaRaw(r, genDeltaDoc(r))
			return ocase{map[string]any{"raw": raw(raw0)}, func() (any, error) {
				l, err := ParseDeltaOperationList(raw0)
				if err != nil {
					return nil, asPy(err)
				}
				return opDumps(l), nil
			}}
		}},
		{"ParseDeltaRejected", "doc.delta_rejected", func(r *rand.Rand) ocase {
			raw0 := genDeltaRaw(r, genDeltaDoc(r))
			return ocase{map[string]any{"raw": raw(raw0)}, func() (any, error) {
				_, err := ParseDeltaOperationList(raw0)
				var inv *OperationsInvalidError
				switch {
				case errors.As(err, &inv):
					out := []any{}
					for _, rj := range inv.Rejected {
						out = append(out, obj("index", int64(rj.Index), "op", f64Wrap(rj.Op), "error", rj.Error))
					}
					return out, nil
				case err != nil:
					return nil, asPy(err)
				}
				return nil, nil
			}}
		}},
		{"Apply", "doc.apply_operations", func(r *rand.Rand) ocase {
			d := genDeltaDoc(r)
			items := []any{}
			var ops []Op
			for range r.IntN(7) {
				item := genDeltaOp(r, d, false)
				if op, errs := ParseOperation(item); errs == nil {
					items = append(items, item)
					ops = append(ops, op)
				}
			}
			return ocase{map[string]any{"document": raw(d.ModelDump()), "operations": raw(items)}, func() (any, error) {
				return ApplyOperations(d, ops).ModelDump(), nil
			}}
		}},
		{"Correction", "doc.delta_correction", func(r *rand.Rand) ocase {
			d := genDeltaDoc(r)
			raw0 := genDeltaRaw(r, d)
			args := map[string]any{"raw": raw(raw0), "document": nil}
			var dp *Document
			if r.IntN(5) != 0 {
				dp = &d
				args["document"] = raw(d.ModelDump())
			}
			return ocase{args, func() (any, error) {
				l, correction, err := firstReplyVerdict(raw0, dp)
				if err != nil {
					return nil, asPy(err)
				}
				if correction != "" {
					return obj("accepted", nil, "correction", correction), nil
				}
				return obj("accepted", opDumps(l), "correction", nil), nil
			}}
		}},
		{"CorrectionPrompt", "doc.correction_prompt", func(r *rand.Rand) ocase {
			msg := phrase(r, 0, 8)
			var rejected []RejectedOperation
			list := []any{}
			for i := range r.IntN(4) {
				op := genDeltaOp(r, genDeltaDoc(r), true)
				e := phrase(r, 1, 6)
				if r.IntN(3) == 0 {
					e = strings.Repeat(e, 100)
				}
				rejected = append(rejected, RejectedOperation{Index: i, Op: op, Error: e})
				list = append(list, obj("index", int64(i), "op", op, "error", e))
			}
			args := map[string]any{"error": raw(obj("cls", pick(r, []string{"ValueError", "Exception"}), "msg", msg)), "rejected": raw(list)}
			return ocase{args, func() (any, error) { return CorrectionPrompt(errors.New(msg), rejected), nil }}
		}},
		{"Unreachable", "doc.unreachable_correction_prompt", func(r *rand.Rand) ocase {
			d := genDeltaDoc(r)
			for i := range d.Sections {
				for j := range d.Sections[i].Blocks {
					if r.IntN(4) == 0 {
						d.Sections[i].Blocks[j].Text = strings.Repeat(d.Sections[i].Blocks[j].Text+" 'q\" Ж\t", 8)
					}
				}
			}
			skipped := genSkipped(r, d)
			anyApplied := r.IntN(2) == 0
			list := make([]any, len(skipped))
			for i, e := range skipped {
				list[i] = e
			}
			args := map[string]any{"skipped": raw(list), "document": raw(d.ModelDump()), "any_applied": anyApplied}
			return ocase{args, func() (any, error) { return UnreachableCorrectionPrompt(skipped, d, anyApplied), nil }}
		}},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) { runOracle(t, tg.fn, tg.gen) })
	}
}
