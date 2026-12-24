// Package kb holds the types and interfaces the parts of knowledge banks share: the store
// (hindsight_api/knowledge/store.py), the splitters (media.py) and the embedders (embedders.py).
package kb

import (
	"context"
	"errors"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Modality is what a passage is embedded as.
type Modality string

const (
	Text  Modality = "text"
	Image Modality = "image"
	Audio Modality = "audio"
	Video Modality = "video"
)

// MediaType is the kind of a document's file.
type MediaType string

const (
	MediaDocument MediaType = "document"
	MediaImage    MediaType = "image"
	MediaAudio    MediaType = "audio"
	MediaVideo    MediaType = "video"
	MediaText     MediaType = "text"
)

// Status is a document's ingest status.
type Status string

const (
	Pending    Status = "pending"
	Processing Status = "processing"
	Ready      Status = "ready"
	Failed     Status = "failed"
)

// Document is a row of kb_documents.
type Document struct {
	ID               string
	Filename         *string
	ContentType      string
	MediaType        MediaType
	SizeBytes        int64
	StorageKey       *string
	ContentHash      string
	Status           Status
	Error            *string
	PassageCount     int
	Tags             []string
	CreatedAt        *time.Time
	UpdatedAt        *time.Time
	SourceDocumentID *string
	ContentTokens    int
}

// RoleVector is an extra vector of a passage; Role is band, page_text, unit or window.
type RoleVector struct {
	Role      string
	N         int
	Embedding []float64
}

// Passage is a row of kb_passages with its vectors.
type Passage struct {
	Index        int
	Modality     Modality
	Text         *string
	Page         *int
	StartMS      *int
	EndMS        *int
	MediaKey     *string
	Embedding    []float64
	ExtraVectors []RoleVector
	ViewOf       *string
}

// StatusUpdate applies only while the document holds StorageKey, when that is set.
type StatusUpdate struct {
	DocumentID string
	Status     Status
	Error      *string
	StorageKey *string
	DropFile   bool
}

// PassageReplacement commits a document's new version: Staged passages written before, then Passages.
type PassageReplacement struct {
	DocumentID string
	Passages   []Passage
	StorageKey *string
	Staged     int
}

// PassageStage writes a piece of the next version out of sight; Staged 0 starts the version over.
type PassageStage struct {
	DocumentID string
	Passages   []Passage
	StorageKey *string
	Staged     int
}

// PassagesReplaced names what the caller has to clean up.
type PassagesReplaced struct {
	StaleMediaKeys     []string
	SkippedDocumentIDs []string
}

// ScoreExplain is one hit's score, step by step.
type ScoreExplain struct {
	FoundBy      []string
	Similarity   float64
	Roles        map[string]float64
	PassageScore float64
	WithDocument float64
	Keyword      float64
}

// SearchHit is one scored passage.
type SearchHit struct {
	Passage  Passage
	Document Document
	Score    float64
	Explain  *ScoreExplain
}

// ArmHit is one entry of one candidate search's own list.
type ArmHit struct {
	DocumentID string
	Index      int
	Score      float64
}

// KeywordTerm is a query word the keyword search used, with its IDF in the bank.
type KeywordTerm struct {
	Term string
	IDF  float64
}

// SearchTrace is filled by Store.Search when given. Arms has the keys vector, extra_vectors, keyword, document;
// Seconds adds up the time of store.candidates_sql, store.score, store.sentences_sql and store.context_sql.
type SearchTrace struct {
	Candidates    int
	KeywordWeight float64
	KeywordTerms  []KeywordTerm
	Arms          map[string][]ArmHit
	Scored        []SearchHit
	Seconds       map[string]float64
}

// PassageRef names one passage.
type PassageRef struct {
	DocumentID string
	Index      int
}

// PassageRange is passages First to Last of a document, inclusive.
type PassageRange struct {
	DocumentID  string
	First, Last int
}

// SearchResult is the hits and every passage within Search.Around of a text hit.
type SearchResult struct {
	Hits   []SearchHit
	Nearby map[PassageRef]Passage
}

// Filters narrow a search; TagGroups holds exact leaves only.
type Filters struct {
	Tags        []string
	TagsMatch   tags.Match
	TagGroups   []tags.Group
	DocumentIDs []string
	MediaTypes  []string
}

// Search is one store search; Trace is filled when set.
type Search struct {
	Vector        []float64
	TopK          int
	Filters       Filters
	TextWeight    float64
	QueryText     *string
	KeywordWeight float64
	Around        int
	Trace         *SearchTrace
}

// DocumentFilter selects a page of a bank's documents.
type DocumentFilter struct {
	Limit, Offset int
	Query         *string
	Status        *string
	MediaType     *string
	Tags          []string
}

type DocumentPage struct {
	Documents []Document
	Total     int
}

type TagCount struct {
	Tag       string
	Documents int
}

type TagPage struct {
	Tags  []TagCount
	Total int
}

type TimeBucket struct {
	Time      time.Time
	Documents int
	Passages  int
}

// BankStats counts a bank's documents and passages.
type BankStats struct {
	DocumentCount  int
	PassageCount   int
	ContentTokens  int
	ReadyCount     int
	FailedCount    int
	PendingCount   int
	ByMediaType    map[string]int
	LastDocumentAt *time.Time
}

// ErrNotKnowledgeBank is Store.Search's answer for a bank that is not a knowledge bank.
var ErrNotKnowledgeBank = errors.New("knowledge bank not found")

// Store is KnowledgeStore: the documents and passages of one bank per call, in the schema of ctx.
type Store interface {
	EnsureReady(ctx context.Context, dimension int) error
	BankCreated(ctx context.Context, bankID string) error
	BankDeleted(ctx context.Context, bankID string) error
	GetDocuments(ctx context.Context, bankID string, ids []string) (map[string]Document, error)
	// PutDocuments returns each document's previous storage key, nil for a new one.
	PutDocuments(ctx context.Context, bankID string, docs []Document) (map[string]*string, error)
	ListDocuments(ctx context.Context, bankID string, f DocumentFilter) (DocumentPage, error)
	SetStatuses(ctx context.Context, bankID string, updates []StatusUpdate) ([]string, error)
	StagePassages(ctx context.Context, bankID string, items []PassageStage) ([]string, error)
	ReplacePassages(ctx context.Context, bankID string, items []PassageReplacement) (PassagesReplaced, error)
	ListPassages(ctx context.Context, bankID string, ids []string) (map[string][]Passage, error)
	PassageRanges(ctx context.Context, bankID string, ranges []PassageRange) (map[PassageRange][]Passage, error)
	DeleteDocuments(ctx context.Context, bankID string, ids []string) ([]Document, error)
	DeleteSomeDocuments(ctx context.Context, bankID string, limit int) (int, error)
	MediaKeys(ctx context.Context, bankID string, ids []string) ([]string, error)
	DerivedDocuments(ctx context.Context, bankID string, ids []string) (map[string][]string, error)
	Search(ctx context.Context, bankID string, s Search) (SearchResult, error)
	ListTags(ctx context.Context, bankID string, pattern *string, limit, offset int) (TagPage, error)
	BankStats(ctx context.Context, bankIDs []string) (map[string]BankStats, error)
	// Timeseries counts documents per trunc ("hour" or "day") created since since.
	Timeseries(ctx context.Context, bankID string, since time.Time, trunc string, mediaType *string) ([]TimeBucket, error)
}

// Draft is PassageDraft: one passage of a split file, before it is embedded.
type Draft struct {
	Modality   Modality
	Text       *string
	Data       []byte
	MIME       string
	Page       *int
	StartMS    *int
	EndMS      *int
	Bands      [][]byte
	EmbedText  *string
	WindowText *string
	ViewOf     *string
}

// MediaError is a file that cannot be split: the worker fails it once and does not retry.
type MediaError struct{ Msg string }

func (e *MediaError) Error() string { return e.Msg }

// PyClass names the exception for the worker's classification of a failed task.
func (e *MediaError) PyClass() string { return "MediaError" }

// Input is EmbedInput: one passage to embed.
type Input struct {
	Modality    Modality
	Text        *string
	Data        []byte
	MIME        string
	Title       *string
	Tags        []string
	ImageTokens *int
}

// QueryInput is a search query: text, an image, a video, or a mix.
type QueryInput struct {
	Text  *string
	Image []byte
	Video []byte
}

// UnsupportedModalityError is a query the embedder has no input for (400).
type UnsupportedModalityError struct{ Msg string }

func (e *UnsupportedModalityError) Error() string { return e.Msg }

func (e *UnsupportedModalityError) PyClass() string { return "UnsupportedModalityError" }

// Embedder is KnowledgeEmbedder. Dimension may need the backend's answer first, so it takes ctx.
type Embedder interface {
	Provider() string
	Model() string
	Modalities() map[Modality]bool
	Dimension(ctx context.Context) (int, error)
	EmbedDocuments(ctx context.Context, items []Input) ([][]float64, error)
	EmbedQuery(ctx context.Context, q QueryInput) ([]float64, error)
}

// Settings is KnowledgeBankSettings: how a bank splits its files, its overrides applied.
type Settings struct {
	TextPassageTokens   int
	PDFPagePixels       int
	PDFBands            bool
	ImageTokens         int
	AudioWindowSeconds  int
	VideoWindowSeconds  int
	MediaOverlapSeconds int
	MaxMediaSeconds     int
	MaxPDFPages         int
	DisabledMediaTypes  []MediaType
}
