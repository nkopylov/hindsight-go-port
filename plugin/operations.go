package plugin

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// OperationValidator is asked before callers' operations and told after them. Embed AllowAll and write only the methods
// you need.
//
// A Validate method refuses with a *Rejection; any other error is answered as a failure of the server. An error of an
// On method is logged and changes nothing.
type OperationValidator interface {
	// Precheck comes before the body of a costly request is read, so keep it cheap. The operation's own method still
	// follows.
	Precheck(ctx context.Context, r *PrecheckRequest) error

	// ValidateRetain may change r.Items. A retain in the background asks twice: when it is queued, and as internal work
	// when it runs.
	ValidateRetain(ctx context.Context, r *RetainRequest) error
	// ValidateRecall may change r.Tags, r.TagsMatch and r.TagGroups.
	ValidateRecall(ctx context.Context, r *RecallRequest) error
	ValidateReflect(ctx context.Context, r *ReflectRequest) error
	OnRetainComplete(ctx context.Context, r *RetainResult) error
	OnRecallComplete(ctx context.Context, r *RecallResult) error
	OnReflectComplete(ctx context.Context, r *ReflectResult) error

	// FilterRetainFacts reviews the memories a retain found before they are stored: one Review for each, or nil to keep
	// all. An error fails the retain. A large document comes in several calls.
	FilterRetainFacts(ctx context.Context, r *RetainFacts) ([]Review, error)
	// FilterConsolidationActions reviews the observations a consolidation is about to write, in the same way.
	FilterConsolidationActions(ctx context.Context, r *ConsolidationActions) ([]Review, error)

	// ReadScope are the groups that everything the caller reads in the bank must satisfy. As in Hindsight, an empty list is
	// no limit, just like nil: for a caller who may read nothing, return a Rejection.
	ReadScope(ctx context.Context, by Actor, bank string) ([]TagGroup, error)
	// WriteScope are the tags the caller may write, as patterns such as project:*, nil without a limit. An empty list
	// that is not nil forbids every write of memories.
	WriteScope(ctx context.Context, by Actor, bank string) ([]string, error)

	// ValidateBankRead may change the tags of the reads that filter by tags: the tree of pages and the searches of
	// pages and mental models.
	ValidateBankRead(ctx context.Context, r *BankReadRequest) error
	ValidateBankWrite(ctx context.Context, r *BankWriteRequest) error
	ValidateCreateBank(ctx context.Context, by Actor, bank string) error
	// ValidateImport comes before an archive with documents is accepted.
	ValidateImport(ctx context.Context, r *ImportRequest) error
	// FilterBankList returns those of the banks that the caller's list may show.
	FilterBankList(ctx context.Context, by Actor, banks []string) ([]string, error)

	ValidateMentalModelGet(ctx context.Context, by Actor, bank, model string) error
	// ValidateMentalModelRefresh has no model when the caller creates one.
	ValidateMentalModelRefresh(ctx context.Context, by Actor, bank, model string) error
	// ValidateMentalModelCandidate checks the text of a refresh before it replaces the stored one. A Rejection with Retry
	// asks for another draft, with the reason in its prompt.
	ValidateMentalModelCandidate(ctx context.Context, r *MentalModelCandidate) error
	OnMentalModelGetComplete(ctx context.Context, r *MentalModelRead) error
	OnMentalModelRefreshComplete(ctx context.Context, r *MentalModelRefresh) error

	// ValidateMemoryUpdate comes after ValidateBankWrite with UpdateMemoryUnit.
	ValidateMemoryUpdate(ctx context.Context, r *MemoryUpdateRequest) error
	OnMemoryUpdateComplete(ctx context.Context, r *MemoryUpdateResult) error
	OnFileConvertComplete(ctx context.Context, r *FileConvertResult) error
	OnSessionTurnsAppended(ctx context.Context, r *SessionTurns) error
	OnSessionSearchComplete(ctx context.Context, r *SessionSearch) error

	// None of the methods above is asked about a knowledge bank.
	ValidateKnowledgeBankRead(ctx context.Context, r *KnowledgeBankReadRequest) error
	ValidateKnowledgeBankWrite(ctx context.Context, r *KnowledgeBankWriteRequest) error
	ValidateCreateKnowledgeBank(ctx context.Context, by Actor, bank string) error
	// FilterKnowledgeBankList is FilterBankList for the list of knowledge banks.
	FilterKnowledgeBankList(ctx context.Context, by Actor, banks []string) ([]string, error)
	OnKnowledgeBankSearchComplete(ctx context.Context, r *KnowledgeBankSearch) error
	OnKnowledgeBankIngestComplete(ctx context.Context, r *KnowledgeBankIngest) error
	OnKnowledgeBankDeleteComplete(ctx context.Context, r *KnowledgeBankDelete) error

	// FilterMCPTools returns those of the tools that the caller may see and call on the bank. With an error all stay.
	FilterMCPTools(ctx context.Context, by Actor, bank string, tools []string) ([]string, error)

	allowAll()
}

// RegisterOperationValidator adds a plugin for HINDSIGHT_API_OPERATION_VALIDATOR_EXTENSION.
func RegisterOperationValidator(name string, constructor func(Settings) (OperationValidator, error)) {
	pluginreg.Add(pluginreg.OperationValidator, name, constructor)
}

// Rejection refuses an operation: the answer is Status, 403 when it is 0, with the reason.
type Rejection struct {
	Reason string
	Status int
	// Retry is read by ValidateMentalModelCandidate only.
	Retry bool
}

func (r *Rejection) Error() string { return "Operation validation failed: " + r.Reason }

// Reject is a Rejection with the status 403.
func Reject(reason string) error { return &Rejection{Reason: reason} }

// Actor is who an operation is for.
type Actor struct {
	Request
	Caller
	// Internal is work the server does by itself: TenantID and KeyID are then those of the request that caused it.
	Internal bool
	// SubOperation is a part of an operation that the validator was already asked about.
	SubOperation bool
	// OperationID is the background operation this work belongs to, "" for a request.
	OperationID string
}

// TagGroup is a condition on the tags of an item.
type TagGroup = tags.Group

// AnyOf is satisfied by an item with at least one of the tags.
func AnyOf(t ...string) TagGroup { return leaf(tags.AnyStrict, t) }

// AllOf is satisfied by an item with all the tags.
func AllOf(t ...string) TagGroup { return leaf(tags.AllStrict, t) }

func leaf(m tags.Match, t []string) TagGroup {
	return TagGroup{Kind: tags.Leaf, Tags: t, Match: m, Resolve: tags.ResolveExact}
}

// And is satisfied when every group is.
func And(groups ...TagGroup) TagGroup { return TagGroup{Kind: tags.And, Filters: groups} }

// Or is satisfied when one of the groups is.
func Or(groups ...TagGroup) TagGroup { return TagGroup{Kind: tags.Or, Filters: groups} }

// Not is satisfied when the group is not.
func Not(group TagGroup) TagGroup { return TagGroup{Kind: tags.Not, Filter: &group} }

// PrecheckRequest is a request whose body was not read yet.
type PrecheckRequest struct {
	By        Actor
	Bank      string
	Operation PrecheckOperation
	// ContentLength is -1 when the client did not say it.
	ContentLength int64
}

// RetainRequest is a retain before any work.
type RetainRequest struct {
	By   Actor
	Bank string
	// Items may be changed, but not added or removed.
	Items []RetainItem
	// Document is the document of all items, "" when they have none or several.
	Document         string
	FactTypeOverride string
	Attachments      []Attachment
}

// RetainItem is one text to remember.
type RetainItem struct {
	Content, Context, Document, Strategy string
	Tags                                 []string
	Metadata                             map[string]string
}

// Attachment is a file in the text of a retain. MediaType is what the client says.
type Attachment struct {
	ID, MediaType, Kind, Filename string
	Bytes                         int64
}

// Sources of a RetainResult.
const (
	FromRetain = "retain"
	FromImport = "import"
)

// RetainResult is a retain that ended well.
type RetainResult struct {
	By               Actor
	Bank             string
	Items            []RetainItem
	Document         string
	FactTypeOverride string
	// MemoryIDs are the new memories of each item.
	MemoryIDs [][]string
	// Source is FromRetain or FromImport. An import calls no model.
	Source string
	// The tokens of the calls to the model. CachedTokens are a part of InputTokens.
	InputTokens, OutputTokens, TotalTokens, CachedTokens, ThoughtsTokens int
	// ProcessedContentTokens is how much text was new and went to the model, nil when unknown.
	ProcessedContentTokens *int
	// FoldedWith are the operations that ran as one. Each is reported, the first with the tokens and the others with 0.
	FoldedWith []string
}

// RecallRequest is a recall before any work.
type RecallRequest struct {
	By                                         Actor
	Bank, Query, Budget                        string
	MaxTokens, MaxEntityTokens, MaxChunkTokens int
	Trace, Entities, Chunks                    bool
	FactTypes                                  []string
	QueryTime                                  *time.Time
	Tags                                       []string
	// TagsMatch is any, all, any_strict, all_strict or exact.
	TagsMatch string
	TagGroups []TagGroup
}

// RecallResult is a recall that ended, with Err when it failed.
type RecallResult struct {
	Request *RecallRequest
	// Memories and their texts.
	Memories []RecalledMemory
	Err      error
}

// RecalledMemory is a memory in the answer of a recall.
type RecalledMemory struct{ ID, Text, FactType string }

// Operations of a ReflectRequest.
const (
	Reflect      = "reflect"
	SessionCheck = "session_check"
)

// ReflectRequest is a reflect before any work.
type ReflectRequest struct {
	By                           Actor
	Bank, Query, Budget, Context string
	// Operation is Reflect, or SessionCheck for the check that a session of a coding agent runs by itself.
	Operation string
}

// ReflectResult is a reflect that ended well.
type ReflectResult struct {
	Request                                *ReflectRequest
	Text                                   string
	InputTokens, OutputTokens, TotalTokens int
}

// Review is a verdict on one memory or observation. The zero value keeps it as it is.
type Review struct {
	Drop bool
	// Tags replace those of the item, nil leaves them.
	Tags []string
}

// RetainFacts are the memories found in a part of a retain.
type RetainFacts struct {
	By             Actor
	Bank, Document string
	Facts          []Fact
}

// Fact is a memory before it is stored.
type Fact struct {
	Text, FactType string
	Tags, Entities []string
}

// ConsolidationActions are the observations that one step of a consolidation writes.
type ConsolidationActions struct {
	By      Actor
	Bank    string
	Actions []ConsolidationAction
}

// ConsolidationAction creates an observation, or updates the one with the id Observation.
type ConsolidationAction struct {
	Update            bool
	Text, Observation string
	// Tags are those of a new observation, or those an update adds.
	Tags            []string
	SourceMemoryIDs []string
	// MergeInto is the observation this one is folded into; Review.Tags then change nothing.
	MergeInto string
}

// BankReadRequest is a read of a bank. Only some reads have tags.
type BankReadRequest struct {
	By        Actor
	Bank      string
	Operation BankRead
	Tags      []string
	TagsMatch string
	TagGroups []TagGroup
}

// BankWriteRequest is a change of a bank.
type BankWriteRequest struct {
	By        Actor
	Bank      string
	Operation BankWrite
}

// ImportRequest is an archive to import into a bank.
type ImportRequest struct {
	By        Actor
	Bank      string
	Documents []ImportDocument
}

// ImportDocument is a document of an archive. Content is "" when the archive has only its memories.
type ImportDocument struct{ ID, Content string }

// MentalModelCandidate is the text of a refresh before it is stored.
type MentalModelCandidate struct {
	By                      Actor
	Bank, Model             string
	Name, SourceQuery       string
	MaxTokens               int
	RefreshMode             string
	CurrentContent, Content string
	// Attempt counts the drafts of this refresh from 0. PreviousRejections are the reasons against the earlier ones.
	Attempt            int
	PreviousRejections []string
}

// MentalModelRead is a mental model or page whose text a caller got.
type MentalModelRead struct {
	By           Actor
	Bank, Model  string
	OutputTokens int
}

// MentalModelRefresh is a refresh in the background that ended well.
type MentalModelRefresh struct {
	By                          Actor
	Bank, Model                 string
	QueryTokens, OutputTokens   int
	FactsUsed, MentalModelsUsed int
}

// MemoryUpdateRequest is a change of one memory by hand.
type MemoryUpdateRequest struct {
	By           Actor
	Bank, Memory string
	// Text is the new text, State is valid or invalidated; nil without a change.
	Text, State *string
	EditsFields bool
}

// MemoryUpdateResult is a memory that was changed by hand.
type MemoryUpdateResult struct {
	By           Actor
	Bank, Memory string
	// Action is edit, invalidate, revert or reason.
	Action string
	// ReembeddedText is the text that was embedded again, "" without one.
	ReembeddedText         string
	ReembeddedTokens       int
	ConsolidationSubmitted bool
}

// FileConvertResult is a file that was turned into text, before its retain.
type FileConvertResult struct {
	By                     Actor
	Bank, Parser, Filename string
	Text                   string
}

// SessionTurns are the new turns of a coding agent's session.
type SessionTurns struct {
	By             Actor
	Bank, Session  string
	Turns, Tokens  int
	FromSeq, ToSeq int64
}

// SessionSearch is a search in the sessions of a bank.
type SessionSearch struct {
	By          Actor
	Bank, Query string
	Results     int
}

// KnowledgeBankReadRequest is a read of a knowledge bank.
type KnowledgeBankReadRequest struct {
	By        Actor
	Bank      string
	Operation KnowledgeBankRead
	// Rerank is whether a search is to be reranked.
	Rerank bool
}

// KnowledgeBankWriteRequest is a change of a knowledge bank.
type KnowledgeBankWriteRequest struct {
	By        Actor
	Bank      string
	Operation KnowledgeBankWrite
}

// KnowledgeBankSearch is a search in a knowledge bank. Reranked is whether the reranker was asked.
type KnowledgeBankSearch struct {
	By              Actor
	Bank, Query     string
	Results, Tokens int
	Reranked        bool
}

// KnowledgeBankIngest is a batch of documents that can now be found. ContentTokens is its text, or media at a fixed rate.
type KnowledgeBankIngest struct {
	By                      Actor
	Bank                    string
	Passages, ContentTokens int
}

// KnowledgeBankDelete is what went with a document or a knowledge bank.
type KnowledgeBankDelete struct {
	By                      Actor
	Bank                    string
	Passages, ContentTokens int
}
