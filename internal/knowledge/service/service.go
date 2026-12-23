// Package service is the knowledge-bank service (hindsight_api/knowledge/service.py): banks and their ingest
// settings, ingest of files and texts, their documents, background operations and search.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// TaskType is the operation and task type of an async ingest.
const TaskType = "knowledge_ingest"

const kindKnowledge = "knowledge"

// Error is a request that cannot be served, with the HTTP status that says why (KnowledgeBankError).
type Error struct {
	Msg    string
	Status int
}

func (e *Error) Error() string   { return e.Msg }
func (e *Error) PyClass() string { return "KnowledgeBankError" }

func refuse(status int, format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...), Status: status}
}

func bankNotFound(bankID string) error { return refuse(404, "knowledge bank '%s' not found", bankID) }

// Kind is how a file is split; "" is a type nothing here splits.
type Kind string

const (
	KindPDF   Kind = "pdf"
	KindImage Kind = "image"
	KindAudio Kind = "audio"
	KindVideo Kind = "video"
	KindText  Kind = "text"
)

// Drafts yields the passages of one file; Next returns nil at the end. Close may come before the end.
type Drafts interface {
	Next(ctx context.Context) (*kb.Draft, error)
	Close() error
}

// Media are the functions of knowledge/media.py the service calls.
type Media struct {
	Classify    func(contentType string, filename *string) Kind
	MediaTypeOf func(kind Kind, filename *string) kb.MediaType
	// Split opens the file at path, which stays there until the Drafts are closed.
	Split     func(ctx context.Context, kind Kind, path string, filename *string, s kb.Settings) (Drafts, error)
	PackLines func(text string, tokens int) []string
	Sentences func(text string) []string
	// JudgePicture is the JPEG a reranker judges a picture by.
	JudgePicture func(data []byte) ([]byte, error)
	// QueryPicture is JudgePicture of a query image, its sides within low and high; nil when they cannot be.
	QueryPicture func(data []byte, low, high int) ([]byte, error)
}

// Overrides is KnowledgeBankOverrides: the settings a bank sets itself; nil follows the server.
type Overrides struct {
	TextPassageTokens   *int
	PDFPagePixels       *int
	PDFBands            *bool
	ImageTokens         *int
	AudioWindowSeconds  *int
	VideoWindowSeconds  *int
	MediaOverlapSeconds *int
	MaxMediaSeconds     *int
	MaxPDFPages         *int
	DisabledMediaTypes  *[]kb.MediaType
}

// BankConfig are the functions of knowledge/bank_config.py the service calls.
type BankConfig struct {
	// Stored reads the overrides out of banks.config; raw is its JSON text, "" for NULL.
	Stored  func(raw string) (Overrides, error)
	Resolve func(o Overrides) kb.Settings
	// Validate merges updates (a null value clears one) into current; its error is a ValueError.
	Validate func(current Overrides, updates *pyjson.OrderedMap) (Overrides, error)
}

// RerankInput is what the reranker reads: a text, or a picture (JPEG) with its text, which may be empty.
type RerankInput struct {
	Text    string
	Picture []byte
}

// Reranker is the knowledge reranker. Scores retries by the reranker's policy and answers one score per document.
type Reranker interface {
	Scores(ctx context.Context, query RerankInput, documents []RerankInput) ([]float64, error)
}

// Files is the file storage; a missing file is a *filestore.NotFoundError.
type Files interface {
	Put(ctx context.Context, key string, data []byte) error
	PutStream(ctx context.Context, key string, r io.Reader) error
	GetMany(ctx context.Context, keys []string) (map[string][]byte, error)
	CopyTo(ctx context.Context, key string, w io.Writer) error
	Size(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	DeletePrefix(ctx context.Context, prefix string) (int64, error)
}

// Deps are the parts the service joins.
type Deps struct {
	Engine     *engine.Engine
	Banks      *banks.Service
	Operations *operations.Service
	Files      Files
	Store      kb.Store
	// Embedder makes the embedder on first use; an error is tried again on the next.
	Embedder func() (kb.Embedder, error)
	// Reranker is nil when none is configured.
	Reranker   Reranker
	Media      Media
	BankConfig BankConfig
}

// Service is KnowledgeService.
type Service struct {
	Deps
	cfg *config.StaticConfig
	// storedConfig reads banks.config of a knowledge bank, "" for none.
	storedConfig func(ctx context.Context, bankID string) (string, error)

	mu       sync.Mutex
	embedder kb.Embedder
}

// New returns the service; nothing is loaded before the first call.
func New(d Deps) *Service {
	s := &Service{Deps: d, cfg: &d.Engine.Config.Static}
	s.storedConfig = s.readStoredConfig
	return s
}

func (s *Service) theEmbedder() (kb.Embedder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.embedder == nil {
		e, err := s.Embedder()
		if err != nil {
			return nil, err
		}
		s.embedder = e
	}
	return s.embedder, nil
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.Engine.Pool.AcquireWithRetry(ctx, time.Duration(s.cfg.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context, name string) string {
	return s.Engine.Names.Table(ctx, name)
}

// storagePrefix is where the files of the bank are kept.
func (s *Service) storagePrefix(ctx context.Context, bankID string) string {
	return banks.StoragePrefix(s.Engine.Names.Schema(ctx), bankID) + "kb/"
}

func (s *Service) tokens() (*tokenizer.Encoding, error) {
	return tokenizer.Get(s.cfg.TokenizerEncoding)
}

// setUp makes the store ready for the embedder's vectors.
func (s *Service) setUp(ctx context.Context) error {
	e, err := s.theEmbedder()
	if err != nil {
		return err
	}
	dimension, err := e.Dimension(ctx)
	if err != nil {
		return err
	}
	return s.Store.EnsureReady(ctx, dimension)
}

func (s *Service) ready(ctx context.Context, rc *engine.RequestContext) (context.Context, error) {
	ctx, err := s.Engine.Authenticate(ctx, rc)
	if err != nil {
		return ctx, err
	}
	return ctx, s.setUp(ctx)
}

func (s *Service) requireBank(ctx context.Context, bankID string) error {
	kind, err := s.Banks.Kind(ctx, bankID)
	if err != nil {
		return err
	}
	if kind == nil || *kind != kindKnowledge {
		return bankNotFound(bankID)
	}
	return nil
}

// openBank authenticates, readies the store and checks the bank.
func (s *Service) openBank(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, error) {
	ctx, err := s.ready(ctx, rc)
	if err != nil {
		return ctx, err
	}
	return ctx, s.requireBank(ctx, bankID)
}

// openBankWithoutVectors is openBank for a call that touches no vector: an unreachable embedder must not stop it.
func (s *Service) openBankWithoutVectors(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, error) {
	ctx, err := s.Engine.Authenticate(ctx, rc)
	if err != nil {
		return ctx, err
	}
	return ctx, s.requireBank(ctx, bankID)
}

// IsValueError reports an error the original raises as a ValueError: permanent for a task, 400 for a request.
func IsValueError(err error) bool {
	var ev *engine.ErrValue
	var pv *pyval.Exception
	return errors.As(err, &ev) || errors.As(err, &pv) && pv.Class == "ValueError" || pyerrors.IsInstance(err, "ValueError")
}

// IsUpstreamError reports an aiohttp.ClientError or UpstreamHTTPError: a remote embedder or reranker that failed.
func IsUpstreamError(err error) bool {
	var ue *url.Error
	return pyerrors.IsInstance(err, "ClientError") || pyerrors.IsInstance(err, "UpstreamHTTPError") ||
		errors.As(err, &ue) && !ue.Timeout()
}

// IsTimeout reports a TimeoutError.
func IsTimeout(err error) bool {
	if pyerrors.IsInstance(err, "TimeoutError") || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, pool.ErrAcquireTimeout) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// pyRepr is repr() of the exception err stands for.
func pyRepr(err error) string {
	return pyerrors.Class(err) + "(" + pyval.Repr(pyerrors.Str(err)) + ")"
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
