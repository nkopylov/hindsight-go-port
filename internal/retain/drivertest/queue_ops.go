package drivertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

// OpWorkerClaimBatch runs one claim cycle of a named worker with the given tasks in flight.
const OpWorkerClaimBatch = "worker_claim_batch"

func init() { Register(OpWorkerClaimBatch, workerClaimBatch) }

var (
	pollersMu sync.Mutex
	pollers   = map[*Env]map[string]*worker.Poller{}
)

func pollerOf(e *Env, workerID string) (*worker.Poller, error) {
	pollersMu.Lock()
	defer pollersMu.Unlock()
	if p := pollers[e][workerID]; p != nil {
		return p, nil
	}
	p, err := worker.New(e.Engine, workerID, func(context.Context, *worker.Task) error {
		return errors.New("the claim driver does not run tasks")
	})
	if err != nil {
		return nil, err
	}
	if pollers[e] == nil {
		pollers[e] = map[string]*worker.Poller{}
	}
	pollers[e][workerID] = p
	return p, nil
}

type claimedOut struct {
	OperationID   string   `json:"operation_id"`
	OperationType string   `json:"operation_type"`
	BankID        string   `json:"bank_id"`
	Folded        []string `json:"folded"`
}

func workerClaimBatch(ctx context.Context, e *Env, a map[string]any) (any, error) {
	id, _ := a["worker_id"].(string)
	p, err := pollerOf(e, id)
	if err != nil {
		return nil, err
	}
	inFlight := map[string]int{}
	if m, ok := a["in_flight"].(map[string]any); ok {
		for k, v := range m {
			n, ok := v.(json.Number)
			if !ok {
				return nil, fmt.Errorf("in_flight[%s] is %T, want a number", k, v)
			}
			i, err := n.Int64()
			if err != nil {
				return nil, err
			}
			inFlight[k] = int(i)
		}
	}
	tasks, err := p.ClaimBatchInFlight(ctx, inFlight)
	if err != nil {
		return nil, err
	}
	out := make([]claimedOut, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, claimedOut{OperationID: t.OperationID, OperationType: t.OperationType, BankID: t.BankID,
			Folded: append([]string{}, t.Folded...)})
	}
	return out, nil
}
