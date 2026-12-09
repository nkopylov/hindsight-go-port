package fold

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"pgregory.net/rapid"
)

func toMember(m *pyjson.OrderedMap) Member {
	str := func(k string) *string {
		v, _ := m.Get(k)
		if s, ok := v.(string); ok {
			return &s
		}
		return nil
	}
	out := Member{OperationID: *str("operation_id"), TenantID: str("tenant_id"), APIKeyID: str("api_key_id"), Strategy: str("strategy")}
	c, _ := m.Get("contents")
	for _, x := range c.([]any) {
		out.Contents = append(out.Contents, x.(*pyjson.OrderedMap))
	}
	if tags, _ := m.Get("document_tags"); tags != nil {
		out.DocumentTags = []string{}
		for _, x := range tags.([]any) {
			out.DocumentTags = append(out.DocumentTags, x.(string))
		}
	}
	v, _ := m.Get("has_file_metadata")
	out.HasFileMetadata = v == true
	return out
}

func TestPropPlanRetainFold(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seed := rapid.Uint64().Draw(t, "seed")
		a := genFoldArgs(rand.New(rand.NewPCG(seed, seed)))
		p, _ := a.Get("primary")
		primary := toMember(p.(*pyjson.OrderedMap))
		var peers []Member
		ps, _ := a.Get("peers")
		for _, x := range ps.([]any) {
			peers = append(peers, toMember(x.(*pyjson.OrderedMap)))
		}
		mp, _ := a.Get("max_peers")
		budget, _ := a.Get("token_budget")
		plan := PlanRetainFold(primary, peers, mp.(int), budget.(int), count)

		if plan.Members[0].OperationID != primary.OperationID {
			t.Fatal("primary is not the first member")
		}
		if len(plan.Members) > max(1, mp.(int)+1) {
			t.Fatalf("%d members over max_peers %d", len(plan.Members), mp.(int))
		}
		if got := append(plan.PeerIDs(), plan.Deferred...); !slices.Equal(got, ids(peers)) {
			t.Fatalf("peers %v + deferred %v is not the peer list %v", plan.PeerIDs(), plan.Deferred, ids(peers))
		}
		if len(plan.Members) > 1 {
			used := 0
			for _, m := range plan.Members {
				used += m.tokens(count)
				if !m.IsAppendOnly() || m.HasFileMetadata {
					t.Fatalf("member %s is not a plain append", m.OperationID)
				}
			}
			if used > budget.(int) {
				t.Fatalf("fold of %d tokens over budget %d", used, budget.(int))
			}
			for _, m := range plan.Members[1:] {
				if !canJoin(primary, m) {
					t.Fatalf("member %s cannot join the primary", m.OperationID)
				}
			}
		}
		if n := len(MergeFoldContents(plan.Members)); n != func() int {
			s := 0
			for _, m := range plan.Members {
				s += len(m.Contents)
			}
			return s
		}() {
			t.Fatalf("merged %d items", n)
		}
	})
}

func TestMaxFoldPeersForRetry(t *testing.T) {
	for _, c := range []struct{ retry, want int }{{-1, 16}, {0, 16}, {1, 8}, {2, 4}, {4, 1}, {5, 0}, {100, 0}} {
		if got := MaxFoldPeersForRetry(c.retry, DefaultMaxFoldPeers); got != c.want {
			t.Errorf("retry %d: %d, want %d", c.retry, got, c.want)
		}
	}
}

func TestMemberRefPayload(t *testing.T) {
	s, err := pyjson.Dumps(MemberRef{OperationID: "op", ItemsCount: 3}.ToPayload(), pyjson.Options{EnsureASCII: true})
	if err != nil || s != `{"operation_id": "op", "items_count": 3}` {
		t.Fatalf("%s %v", s, err)
	}
}
