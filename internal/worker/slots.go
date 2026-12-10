package worker

import (
	"context"
	"maps"

	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

// AvailableSlots is the free capacity of each reserved pool, in reservation order, and of the
// shared pool: in-flight tasks past their type's reservation occupy shared slots.
func AvailableSlots(maxSlots int, reservations []queue.Reservation, inFlight int, byType map[string]int) ([]queue.Reservation, int) {
	out := make([]queue.Reservation, len(reservations))
	inReserved, total := 0, 0
	for i, r := range reservations {
		n := byType[r.Type]
		out[i] = queue.Reservation{Type: r.Type, Limit: max(0, r.Limit-n)}
		inReserved += min(r.Limit, n)
		total += r.Limit
	}
	return out, max(0, max(0, maxSlots-total)-max(0, inFlight-inReserved))
}

// AccountTasks charges each claimed task to its type's reserved pool while that has room, else
// to the shared pool, and returns the shared pool left; reserved is updated in place.
func AccountTasks(reserved []queue.Reservation, shared int, opTypes []string) int {
	for _, t := range opTypes {
		taken := false
		for i := range reserved {
			if reserved[i].Type == t && reserved[i].Limit > 0 {
				reserved[i].Limit--
				taken = true
				break
			}
		}
		if !taken {
			shared--
		}
	}
	return shared
}

// ClaimBatchInFlight runs one claim cycle with byType as the tasks in flight, without starting
// the claimed tasks.
func (p *Poller) ClaimBatchInFlight(ctx context.Context, byType map[string]int) ([]*Task, error) {
	n := 0
	for _, v := range byType {
		n += v
	}
	p.mu.Lock()
	p.inFlight, p.byType = n, maps.Clone(byType)
	p.mu.Unlock()
	return p.claimBatch(ctx)
}
