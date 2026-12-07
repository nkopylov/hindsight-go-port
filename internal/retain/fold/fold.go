// Package fold plans the claim-time coalescing of queued appends to one document into a single
// retain execution.
package fold

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// DefaultMaxFoldPeers is the fold width on a first attempt.
const DefaultMaxFoldPeers = 16

// Member is one submitted operation taking part in a folded execution. Nil pointers and a nil
// DocumentTags are Python's None.
type Member struct {
	OperationID     string
	Contents        []*pyjson.OrderedMap
	TenantID        *string
	APIKeyID        *string
	DocumentTags    []string
	Strategy        *string
	HasFileMetadata bool
}

// IsAppendOnly reports whether the operation has items and every one appends to its document.
func (m Member) IsAppendOnly() bool {
	if len(m.Contents) == 0 {
		return false
	}
	for _, item := range m.Contents {
		if v, _ := item.Get("update_mode"); v != "append" {
			return false
		}
	}
	return true
}

func (m Member) tokens(count func(string) int) int {
	n := 0
	for _, item := range m.Contents {
		v, _ := item.Get("content")
		s, _ := v.(string)
		n += count(s)
	}
	return n
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sortedTags(tags []string) []string {
	out := slices.Clone(tags)
	slices.Sort(out)
	return out
}

func canJoin(primary, peer Member) bool {
	return peer.IsAppendOnly() && !peer.HasFileMetadata &&
		samePtr(peer.TenantID, primary.TenantID) && samePtr(peer.APIKeyID, primary.APIKeyID) &&
		slices.Equal(sortedTags(peer.DocumentTags), sortedTags(primary.DocumentTags)) &&
		samePtr(peer.Strategy, primary.Strategy)
}

// Plan is the primary followed by the peers folded into it, and the ids left pending.
type Plan struct {
	Members  []Member
	Deferred []string
}

// PeerIDs are the ids of the folded peers.
func (p Plan) PeerIDs() []string {
	ids := []string{}
	for _, m := range p.Members[1:] {
		ids = append(ids, m.OperationID)
	}
	return ids
}

func ids(ms []Member) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.OperationID
	}
	return out
}

// MaxFoldPeersForRetry halves the fold width per retry.
func MaxFoldPeersForRetry(retryCount, base int) int {
	if retryCount <= 0 {
		return base
	}
	return max(0, base>>retryCount)
}

// PlanRetainFold takes the longest prefix of peers (ordered by created_at, operation_id) that can
// join an append-only primary: same tenant, API key, sorted document_tags and strategy, append-only
// without file metadata, within tokenBudget counting the primary, and at most maxPeers of them.
func PlanRetainFold(primary Member, peers []Member, maxPeers, tokenBudget int, count func(string) int) Plan {
	plan := Plan{Members: []Member{primary}, Deferred: []string{}}
	if maxPeers <= 0 || !primary.IsAppendOnly() || primary.HasFileMetadata {
		plan.Deferred = ids(peers)
		return plan
	}
	used := primary.tokens(count)
	for i, peer := range peers {
		if len(plan.Members) > maxPeers || !canJoin(primary, peer) {
			plan.Deferred = ids(peers[i:])
			break
		}
		t := peer.tokens(count)
		if used+t > tokenBudget {
			plan.Deferred = ids(peers[i:])
			break
		}
		used += t
		plan.Members = append(plan.Members, peer)
	}
	return plan
}

// MergeFoldContents concatenates the members' contents in member order.
func MergeFoldContents(members []Member) []*pyjson.OrderedMap {
	merged := []*pyjson.OrderedMap{}
	for _, m := range members {
		merged = append(merged, m.Contents...)
	}
	return merged
}

// MemberRef is a fold member as the execution sees it: which operation and how many items it
// contributed.
type MemberRef struct {
	OperationID string
	ItemsCount  int
}

// ToPayload is the member's task-payload form.
func (r MemberRef) ToPayload() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("operation_id", r.OperationID)
	m.Set("items_count", r.ItemsCount)
	return m
}
