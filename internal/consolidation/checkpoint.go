package consolidation

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
)

// StatusCancelled is the status of a job that stopped at a checkpoint.
const StatusCancelled = "cancelled"

// Cancelled is the job's checkpoint after each batch has committed: true when the operation was
// cancelled or deleted, and the job must stop with StatusCancelled. A job without an operation
// never stops here, and a failed read counts as alive.
func Cancelled(ctx context.Context, e *engine.Engine, bankID, operationID string) bool {
	if operationID == "" || operations.CheckOpAlive(ctx, e, operationID) {
		return false
	}
	slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s operation %s cancelled, stopping early", bankID, operationID))
	return true
}
