package plugin

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
)

// MemoryDefense screens what is about to be stored in a bank whose memory_defense policy is on.
type MemoryDefense interface {
	// Screen fails the retain when it returns an error.
	Screen(ctx context.Context, it DefenseItem) (DefenseDecision, error)
}

// DefenseItem is one item of a retain.
type DefenseItem struct {
	Rules []DefenseRule
	Bank  string
	// Document is "" for an item without one.
	Document string
	Content  string
	Tags     []string
}

// DefenseRule is a rule of the bank's policy.
type DefenseRule struct {
	// On is the detector the rule is about, Action is allow, redact or block.
	On, Action string
	Exclude    []string
}

// Actions of a DefenseDecision.
const (
	Allow  = "allow"
	Redact = "redact"
	Block  = "block"
)

// DefenseDecision is what happens to an item. The zero value allows it.
type DefenseDecision struct {
	Action string
	// Content is stored instead of the item's when Action is Redact.
	Content string
	// Detector, Message and the rest go to the webhook, the audit log and the answer of a blocked retain. Never put the
	// secret itself there.
	Detector, Message string
	MatchedTypes      []string
	Hits              []DefenseHit
}

// DefenseHit is one match, with a preview that does not give the secret away.
type DefenseHit struct{ Detector, Preview string }

// RegisterMemoryDefense adds a plugin for HINDSIGHT_API_MEMORY_DEFENSE_EXTENSION.
func RegisterMemoryDefense(name string, constructor func(Settings) (MemoryDefense, error)) {
	pluginreg.Add(pluginreg.MemoryDefense, name, constructor)
}
