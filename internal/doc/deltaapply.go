package doc

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// AppliedDelta is the outcome of ApplyOperations: the new document and the audit entries of the
// operations applied and skipped (each with its "reason").
type AppliedDelta struct {
	Document Document
	Applied  []*pyjson.OrderedMap
	Skipped  []*pyjson.OrderedMap
}

// Changed reports whether any operation was applied.
func (a AppliedDelta) Changed() bool { return len(a.Applied) > 0 }

// ModelDump returns the outcome as an ordered map: document, applied, skipped.
func (a AppliedDelta) ModelDump() *pyjson.OrderedMap {
	list := func(es []*pyjson.OrderedMap) []any {
		out := make([]any, len(es))
		for i, e := range es {
			out[i] = e
		}
		return out
	}
	m := pyjson.NewOrderedMap()
	m.Set("document", a.Document.ModelDump())
	m.Set("applied", list(a.Applied))
	m.Set("skipped", list(a.Skipped))
	return m
}

func isTableRow(line string) bool { return strings.HasPrefix(pyfmt.LStrip(line), "|") }

func isSpaceRune(r rune) bool { return pyfmt.IsSpace(string(r)) }

// isTableSeparator matches a line of optional whitespace, an optional "|", whitespace or ":",
// then two or more "-", then only whitespace, ":", "|" and "-".
func isTableSeparator(line string) bool {
	i := strings.Index(line, "--")
	if i < 0 {
		return false
	}
	pipe := false
	for _, r := range line[:i] {
		switch {
		case isSpaceRune(r) && !pipe:
		case r == '|' && !pipe:
			pipe = true
		case isSpaceRune(r) || r == ':':
			pipe = true
		default:
			return false
		}
	}
	for _, r := range line[i+2:] {
		if !isSpaceRune(r) && r != ':' && r != '|' && r != '-' {
			return false
		}
	}
	return true
}

func allTableRows(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	for _, l := range lines {
		if !isTableRow(l) {
			return false
		}
	}
	return true
}

func anySeparator(lines []string) bool {
	for _, l := range lines {
		if isTableSeparator(l) {
			return true
		}
	}
	return false
}

func isTable(text string) bool {
	lines := pyfmt.SplitLines(text, false)
	return len(lines) >= 2 && allTableRows(lines) && anySeparator(lines)
}

func isOrphanTableRows(text string) bool {
	lines := pyfmt.SplitLines(text, false)
	return allTableRows(lines) && !anySeparator(lines)
}

// ApplyOperations applies ops to a copy of d. An operation naming an unknown section or block,
// a block of another section, an unknown after_section_id, or empty block text is skipped with a
// reason; the rest apply in order.
func ApplyOperations(d Document, ops []Op) AppliedDelta {
	doc := d.Clone()
	applied := []*pyjson.OrderedMap{}
	skipped := []*pyjson.OrderedMap{}
	reserved := doc.BlockIDs()
	added := map[string]string{}

	skip := func(op Op, reason string) {
		e := op.summary()
		e.Set("reason", reason)
		skipped = append(skipped, e)
	}
	newBlock := func(text string) Block {
		normalized := NormalizeBlockText(text)
		id := MakeBlockID(normalized, reserved)
		reserved[id] = true
		return Block{ID: id, Text: normalized}
	}
	resolveSectionAnchor := func(anchor string) int {
		candidates := []string{anchor}
		if id, ok := added[anchor]; ok {
			candidates = append(candidates, id)
		}
		candidates = append(candidates, SlugifyHeading(anchor))
		for _, c := range candidates {
			if i := doc.SectionIndex(c); i >= 0 {
				return i
			}
		}
		for i, s := range doc.Sections {
			if s.Heading == anchor {
				return i
			}
		}
		return -1
	}
	resolveBlock := func(op Op, s *Section, blockID string) int {
		if i := s.BlockIndex(blockID); i >= 0 {
			return i
		}
		for _, other := range doc.Sections {
			if other.BlockIndex(blockID) >= 0 {
				skip(op, "block_id "+blockID+" belongs to section "+other.ID+", not "+s.ID)
				return -1
			}
		}
		skip(op, "unknown block_id: "+blockID)
		return -1
	}
	mergeOrphanRows := func(op Op, s *Section, position int) bool {
		if position == 0 || !isOrphanTableRows(op.Text) {
			return false
		}
		target := &s.Blocks[position-1]
		if !isTable(target.Text) {
			return false
		}
		target.Text = target.Text + "\n" + NormalizeBlockText(op.Text)
		e := op.summary()
		e.Set("merged_into_block_id", target.ID)
		applied = append(applied, e)
		return true
	}
	emptyText := func(op Op) bool {
		if pyfmt.Strip(op.Text) != "" {
			return false
		}
		skip(op, "block text is empty")
		return true
	}
	section := func(op Op) *Section {
		s := doc.SectionByID(op.SectionID)
		if s == nil {
			skip(op, "unknown section_id: "+op.SectionID)
		}
		return s
	}
	newBlocks := func(texts []string) []Block {
		out := []Block{}
		for _, t := range texts {
			if pyfmt.Strip(t) != "" {
				out = append(out, newBlock(t))
			}
		}
		return out
	}

	for _, op := range ops {
		switch op.Kind {
		case OpAppendBlock:
			s := section(op)
			if s == nil || emptyText(op) {
				continue
			}
			if !mergeOrphanRows(op, s, len(s.Blocks)) {
				s.Blocks = append(s.Blocks, newBlock(op.Text))
				applied = append(applied, op.summary())
			}
		case OpInsertBlock:
			s := section(op)
			if s == nil || emptyText(op) {
				continue
			}
			position := 0
			if op.AfterBlockID != nil {
				anchor := resolveBlock(op, s, *op.AfterBlockID)
				if anchor < 0 {
					continue
				}
				position = anchor + 1
			}
			if !mergeOrphanRows(op, s, position) {
				b := newBlock(op.Text)
				s.Blocks = append(s.Blocks[:position], append([]Block{b}, s.Blocks[position:]...)...)
				applied = append(applied, op.summary())
			}
		case OpReplaceBlock:
			s := section(op)
			if s == nil || emptyText(op) {
				continue
			}
			i := resolveBlock(op, s, op.BlockID)
			if i < 0 {
				continue
			}
			s.Blocks[i] = Block{ID: op.BlockID, Text: NormalizeBlockText(op.Text)}
			applied = append(applied, op.summary())
		case OpRemoveBlock:
			s := section(op)
			if s == nil {
				continue
			}
			i := resolveBlock(op, s, op.BlockID)
			if i < 0 {
				continue
			}
			s.Blocks = append(s.Blocks[:i], s.Blocks[i+1:]...)
			applied = append(applied, op.summary())
		case OpAddSection:
			existing := map[string]bool{}
			for _, s := range doc.Sections {
				existing[s.ID] = true
			}
			base := SlugifyHeading(op.Heading)
			if op.NewID != nil && *op.NewID != "" {
				base = *op.NewID
			}
			id := MakeUniqueID(base, existing)
			ns := Section{ID: id, Heading: op.Heading, Level: op.Level, Blocks: newBlocks(op.Blocks)}
			if op.AfterSectionID == nil {
				doc.Sections = append(doc.Sections, ns)
			} else {
				idx := resolveSectionAnchor(*op.AfterSectionID)
				if idx < 0 {
					skip(op, "unknown after_section_id: "+*op.AfterSectionID)
					continue
				}
				addedHere := map[string]bool{}
				for _, v := range added {
					addedHere[v] = true
				}
				idx++
				for idx < len(doc.Sections) && addedHere[doc.Sections[idx].ID] {
					idx++
				}
				doc.Sections = append(doc.Sections[:idx], append([]Section{ns}, doc.Sections[idx:]...)...)
			}
			e := op.summary()
			e.Set("assigned_id", id)
			applied = append(applied, e)
			added[op.Heading] = id
			if op.NewID != nil {
				added[*op.NewID] = id
			}
		case OpRemoveSection:
			i := doc.SectionIndex(op.SectionID)
			if i < 0 {
				skip(op, "unknown section_id: "+op.SectionID)
				continue
			}
			doc.Sections = append(doc.Sections[:i], doc.Sections[i+1:]...)
			applied = append(applied, op.summary())
		case OpReplaceSectionBlocks:
			s := section(op)
			if s == nil {
				continue
			}
			s.Blocks = newBlocks(op.Blocks)
			applied = append(applied, op.summary())
		case OpRenameSection:
			s := section(op)
			if s == nil {
				continue
			}
			s.Heading = op.NewHeading
			applied = append(applied, op.summary())
		}
	}
	return AppliedDelta{Document: PromoteEmbeddedHeadings(doc, reserved), Applied: applied, Skipped: skipped}
}
