// Package doc is the structured mental-model document: sections of opaque markdown blocks, the
// lossless markdown split, the render, and the validation and JSON dump of the stored structure.
package doc

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	SchemaVersion     = 2
	PreambleSectionID = "preamble"
)

// Block is one verbatim markdown fragment.
type Block struct {
	ID   string
	Text string
}

// Section is a heading (empty for the preamble) at Level 1..6 and its blocks.
type Section struct {
	ID      string
	Heading string
	Level   int
	Blocks  []Block
}

// Document is the schema-v2 structured document.
type Document struct {
	Version  int
	Sections []Section
}

// Canonical is a markdown document together with the structure it renders from.
type Canonical struct {
	Markdown  string
	Structure Document
}

// NewDocument returns a document of the current schema version holding sections.
func NewDocument(sections []Section) Document {
	return Document{Version: SchemaVersion, Sections: sections}
}

func (s *Section) BlockByID(id string) *Block {
	if i := s.BlockIndex(id); i >= 0 {
		return &s.Blocks[i]
	}
	return nil
}

// BlockIndex is the index of block id, or -1.
func (s *Section) BlockIndex(id string) int {
	for i, b := range s.Blocks {
		if b.ID == id {
			return i
		}
	}
	return -1
}

func (d *Document) SectionByID(id string) *Section {
	if i := d.SectionIndex(id); i >= 0 {
		return &d.Sections[i]
	}
	return nil
}

// SectionIndex is the index of section id, or -1.
func (d *Document) SectionIndex(id string) int {
	for i, s := range d.Sections {
		if s.ID == id {
			return i
		}
	}
	return -1
}

// BlockIDs is the set of every block id in the document.
func (d *Document) BlockIDs() map[string]bool {
	out := map[string]bool{}
	for _, s := range d.Sections {
		for _, b := range s.Blocks {
			out[b.ID] = true
		}
	}
	return out
}

// Clone is a deep copy.
func (d Document) Clone() Document {
	out := Document{Version: d.Version, Sections: make([]Section, len(d.Sections))}
	for i, s := range d.Sections {
		s.Blocks = append([]Block(nil), s.Blocks...)
		out.Sections[i] = s
	}
	return out
}

var slugRx = regexp.MustCompile(`[^a-z0-9]+`)

// SlugifyHeading is the section id base of a heading; "section" when nothing ASCII survives.
func SlugifyHeading(heading string) string {
	slug := pyfmt.StripChars(slugRx.ReplaceAllString(pyfmt.Lower(pyfmt.Strip(heading)), "-"), "-")
	if slug == "" {
		return "section"
	}
	return slug
}

// MakeUniqueID returns base, or base-2, base-3, ... the first not in existing.
func MakeUniqueID(base string, existing map[string]bool) string {
	if !existing[base] {
		return base
	}
	i := 2
	for existing[base+"-"+strconv.Itoa(i)] {
		i++
	}
	return base + "-" + strconv.Itoa(i)
}

// MakeBlockID is "b" + the first 8 hex digits of sha1(text), made unique against existing.
// The caller adds the result to existing.
func MakeBlockID(text string, existing map[string]bool) string {
	sum := sha1.Sum([]byte(text))
	return MakeUniqueID("b"+hex.EncodeToString(sum[:])[:8], existing)
}
