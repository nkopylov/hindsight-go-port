package fold

import (
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ported from the pure part of test_retain_document_serialization.py.

func charCount(s string) int { return len([]rune(s)) }

type memberOpt struct {
	apiKey     *string
	updateMode *string
	tags       []string
	strategy   *string
	file       bool
}

func ptrTo(s string) *string { return &s }

func member(id, content string, o memberOpt) Member {
	item := pyjson.NewOrderedMap()
	item.Set("content", content)
	item.Set("document_id", "doc")
	mode := o.updateMode
	if mode == nil {
		mode = ptrTo("append")
	}
	if *mode != "" {
		item.Set("update_mode", *mode)
	}
	key := o.apiKey
	if key == nil {
		key = ptrTo("k1")
	}
	return Member{OperationID: id, Contents: []*pyjson.OrderedMap{item}, TenantID: ptrTo("t1"), APIKeyID: key,
		DocumentTags: o.tags, Strategy: o.strategy, HasFileMetadata: o.file}
}

func plan(primary Member, peers []Member, maxPeers, budget int) Plan {
	return PlanRetainFold(primary, peers, maxPeers, budget, charCount)
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestUpstreamFoldTakesPeersInSubmissionOrder(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{}), []Member{member("op2", "two", memberOpt{}), member("op3", "three", memberOpt{})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{"op2", "op3"})
	var contents []string
	for _, c := range MergeFoldContents(p.Members) {
		v, _ := c.Get("content")
		contents = append(contents, v.(string))
	}
	eq(t, "contents", contents, []string{"one", "two", "three"})
	eq(t, "deferred", p.Deferred, []string{})
}

func TestUpstreamFoldStopsAtTheTokenBudget(t *testing.T) {
	p := plan(member("op1", strings.Repeat("a", 10), memberOpt{}),
		[]Member{member("op2", strings.Repeat("b", 10), memberOpt{}), member("op3", strings.Repeat("c", 10), memberOpt{})}, 8, 25)
	eq(t, "peer_ids", p.PeerIDs(), []string{"op2"})
	eq(t, "deferred", p.Deferred, []string{"op3"})
}

func TestUpstreamFoldNeverSkipsATurnToReachALaterOne(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{}), []Member{member("op2", "two", memberOpt{apiKey: ptrTo("other-key")}), member("op3", "three", memberOpt{})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
	eq(t, "deferred", p.Deferred, []string{"op2", "op3"})
}

func TestUpstreamFoldRespectsMaxPeers(t *testing.T) {
	var peers []Member
	for _, id := range []string{"op2", "op3", "op4", "op5", "op6", "op7"} {
		peers = append(peers, member(id, "x", memberOpt{}))
	}
	p := plan(member("op1", "x", memberOpt{}), peers, 2, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{"op2", "op3"})
	eq(t, "deferred", p.Deferred, []string{"op4", "op5", "op6", "op7"})
}

func TestUpstreamReplaceModeNeverFolds(t *testing.T) {
	p := plan(member("op1", "first body", memberOpt{updateMode: ptrTo("replace")}), []Member{member("op2", "second body", memberOpt{updateMode: ptrTo("replace")})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
	eq(t, "deferred", p.Deferred, []string{"op2"})
}

func TestUpstreamAppendPrimaryDoesNotSwallowAReplacePeer(t *testing.T) {
	p := plan(member("op1", "a turn", memberOpt{}),
		[]Member{member("op2", "a fresh body", memberOpt{updateMode: ptrTo("replace")}), member("op3", "another turn", memberOpt{})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
	eq(t, "deferred", p.Deferred, []string{"op2", "op3"})
}

func TestUpstreamItemWithoutUpdateModeIsNotFoldable(t *testing.T) {
	p := plan(member("op1", "a turn", memberOpt{}), []Member{member("op2", "plain item", memberOpt{updateMode: ptrTo("")})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
}

func TestUpstreamFoldRequiresMatchingDocumentTags(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{tags: []string{"a"}}), []Member{member("op2", "two", memberOpt{tags: []string{"a", "b"}})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
	eq(t, "deferred", p.Deferred, []string{"op2"})
}

func TestUpstreamFoldIgnoresDocumentTagOrdering(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{tags: []string{"a", "b"}}), []Member{member("op2", "two", memberOpt{tags: []string{"b", "a"}})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{"op2"})
}

func TestUpstreamFoldRequiresMatchingStrategy(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{strategy: ptrTo("fast")}), []Member{member("op2", "two", memberOpt{strategy: ptrTo("thorough")})}, 8, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
}

func TestUpstreamFileBackedRetainNeverFolds(t *testing.T) {
	asPrimary := plan(member("op1", "converted", memberOpt{file: true}), []Member{member("op2", "a turn", memberOpt{})}, 8, 1000)
	eq(t, "as primary", asPrimary.PeerIDs(), []string{})
	asPeer := plan(member("op1", "a turn", memberOpt{}), []Member{member("op2", "converted", memberOpt{file: true})}, 8, 1000)
	eq(t, "as peer", asPeer.PeerIDs(), []string{})
}

func TestUpstreamFoldWidthNarrowsWithRetriesUntilThePoisonRunsAlone(t *testing.T) {
	for _, c := range []struct{ retry, want int }{{0, DefaultMaxFoldPeers}, {1, DefaultMaxFoldPeers / 2}, {2, DefaultMaxFoldPeers / 4}, {99, 0}} {
		if got := MaxFoldPeersForRetry(c.retry, DefaultMaxFoldPeers); got != c.want {
			t.Errorf("retry %d: %d, want %d", c.retry, got, c.want)
		}
	}
}

func TestUpstreamFoldWithZeroWidthDefersEveryPeer(t *testing.T) {
	p := plan(member("op1", "one", memberOpt{}), []Member{member("op2", "two", memberOpt{})}, 0, 1000)
	eq(t, "peer_ids", p.PeerIDs(), []string{})
	eq(t, "deferred", p.Deferred, []string{"op2"})
}

func TestUpstreamOversizedPrimaryStillRunsAlone(t *testing.T) {
	p := plan(member("op1", strings.Repeat("a", 500), memberOpt{}), []Member{member("op2", "b", memberOpt{})}, 8, 100)
	if p.Members[0].OperationID != "op1" {
		t.Errorf("first member %s", p.Members[0].OperationID)
	}
	eq(t, "peer_ids", p.PeerIDs(), []string{})
}
