// Package extract turns the retain LLM's fact-extraction replies into extracted facts: the reply
// envelope check, the lenient per-fact parse (labels included), the date handling, causal index
// conversion, temporal offsets, the verbatim collapse and the LLM-free chunks mode.
package extract

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// CausalRelation is a validated causal link from a fact to an earlier one.
type CausalRelation struct {
	RelationType    string
	TargetFactIndex int
}

// Fact is one fact of a chunk as the lenient parse built it. A nil slice is Python None.
// FromAttachments holds int64 or *big.Int values.
type Fact struct {
	Fact            string
	FactType        string
	OccurredStart   *string
	OccurredEnd     *string
	Entities        []string
	CausalRelations []CausalRelation
	FromAttachments []any
}

// Content is the part of a retain content item extraction reads.
type Content struct {
	Content   string
	Context   string
	EventDate *pyiso.Zoned
	// EventDateDefaulted: the item had no date, and EventDate is the time of this attempt.
	EventDateDefaulted bool
	Metadata           *pyjson.OrderedMap
	Tags               []string
	ObservationScopes  any
	// AgentName primes a narrator; neither retain nor the dry run sets it.
	AgentName string
	// ContextBefore and ContextAfter are the neighbouring chunks of the same document, shown as
	// read-only context and trimmed to ChunkContextTokens.
	ContextBefore, ContextAfter string
	// EarlierText is the stored conversation an append on a scan bank adds to.
	EarlierText string
	// DocumentChunkIndex is the item's place in its document when it is one chunk already cut from
	// a longer one; DocumentChunkCount is nil when that document's count is unknown.
	DocumentChunkIndex, DocumentChunkCount *int
}

// ChunkMetadata describes one extracted chunk; ChunkIndex is global across the contents.
type ChunkMetadata struct {
	ChunkText    string
	FactCount    int
	ContentIndex int
	ChunkIndex   int
}

// ExtractedFact is a fact ready for embedding and storage.
type ExtractedFact struct {
	FactText          string
	FactType          string
	Entities          []string
	OccurredStart     *pyiso.Zoned
	OccurredEnd       *pyiso.Zoned
	Where             *string
	CausalRelations   []CausalRelation
	ContentIndex      int
	ChunkIndex        int
	Context           string
	MentionedAt       *pyiso.Zoned
	Metadata          *pyjson.OrderedMap
	Tags              []string
	AttachmentIDs     []string
	ObservationScopes any
}

// ChunkResult is one chunk of a content's extraction: its text and how many of the content's
// facts, in order, came from it.
type ChunkResult struct {
	Text      string
	FactCount int
}

// ContentResult is the extraction of one content: its facts and chunks.
type ContentResult struct {
	Facts  []Fact
	Chunks []ChunkResult
}

// Config is the resolved bank config extraction reads.
type Config struct {
	Mode                     string
	CausalLinks              bool
	EntityLabels             any
	EntitiesAllowFreeForm    bool
	DefaultObservationScopes any
	DefaultTimezone          string
}
