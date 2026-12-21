package recall

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// RetrievalResult is one row an arm returned, before fusion. Nil pointers and nil slices are None.
type RetrievalResult struct {
	ID            string
	Text          string
	FactType      string
	Context       *string
	EventDate     *time.Time
	OccurredStart *time.Time
	OccurredEnd   *time.Time
	MentionedAt   *time.Time
	DocumentID    *string
	ChunkID       *string
	Tags          []string
	Metadata      *pyjson.OrderedMap
	// OtherMetadata is stored metadata that is neither a JSON object nor null.
	OtherMetadata any
	ProofCount    *int64

	EntityIDs       []string
	SourceMemoryIDs []string
	AttachmentIDs   []string

	Similarity        *float64
	BM25Score         *float64
	Activation        *float64
	TemporalScore     *float64
	TemporalProximity *float64
}

// ObservationProofCount is ProofCount for an observation and nil for other types, whose column
// default of 1 counts nothing.
func (r *RetrievalResult) ObservationProofCount() *int64 {
	if r.FactType != "observation" || r.ProofCount == nil {
		return nil
	}
	n := *r.ProofCount
	return &n
}

// ArmScores holds each arm's raw score for a fused document; nil means that arm did not surface it.
type ArmScores struct {
	Semantic *float64
	Keyword  *float64
}

// SourceRank is one "<arm>_rank" entry of a fused document.
type SourceRank struct {
	Key  string
	Rank int
}

// SourceRanks keeps "<arm>_rank" entries in first-insertion order; setting a present key replaces
// its rank in place.
type SourceRanks []SourceRank

func (s SourceRanks) Get(key string) (int, bool) {
	for _, e := range s {
		if e.Key == key {
			return e.Rank, true
		}
	}
	return 0, false
}

func (s *SourceRanks) Set(key string, rank int) {
	for i := range *s {
		if (*s)[i].Key == key {
			(*s)[i].Rank = rank
			return
		}
	}
	*s = append(*s, SourceRank{key, rank})
}

// MergedCandidate is a document after fusion. Retrieval is the first arm row seen for its id.
type MergedCandidate struct {
	Retrieval   *RetrievalResult
	RRFScore    float64
	RRFRank     int
	SourceRanks SourceRanks
	ArmScores   ArmScores
}

func (m *MergedCandidate) ID() string { return m.Retrieval.ID }

// ScoredResult is a candidate after reranking and combined scoring. NewScoredResult sets the
// neutral component values.
type ScoredResult struct {
	Candidate *MergedCandidate

	CrossEncoderScore           float64
	CrossEncoderScoreNormalized float64

	RRFNormalized float64
	Recency       float64
	Temporal      float64
	ProofNorm     float64
	RecencyBoost  float64

	CombinedScore float64
	Weight        float64
}

func NewScoredResult(c *MergedCandidate) *ScoredResult {
	return &ScoredResult{Candidate: c, Recency: 0.5, Temporal: 0.5, ProofNorm: 0.5, RecencyBoost: 1.0}
}

func (s *ScoredResult) ID() string { return s.Candidate.Retrieval.ID }

func (s *ScoredResult) Retrieval() *RetrievalResult { return s.Candidate.Retrieval }
