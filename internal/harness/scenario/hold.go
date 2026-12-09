package scenario

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// HeldRetryAt is the next_retry_at the hold trigger gives a held row: later than any clock a run
// reaches, so the claim's next_retry_at <= NOW() never matches it.
var HeldRetryAt = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// InstallHold creates trigger harness_hold_ops on schema's async_operations: every row inserted
// with an operation_type in types gets next_retry_at = HeldRetryAt. Test databases only.
func InstallHold(ctx context.Context, db Querier, schema string, types []string) error {
	lits := make([]string, len(types))
	for i, t := range types {
		lits[i] = "'" + strings.ReplaceAll(t, "'", "''") + "'"
	}
	_, err := db.Exec(ctx, fmt.Sprintf(`
CREATE SCHEMA IF NOT EXISTS harness;
CREATE OR REPLACE FUNCTION harness.hold_op() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.next_retry_at := '%s';
    RETURN NEW;
END
$$;
CREATE OR REPLACE TRIGGER harness_hold_ops BEFORE INSERT ON %s FOR EACH ROW
    WHEN (NEW.operation_type IN (%s)) EXECUTE FUNCTION harness.hold_op();
`, HeldRetryAt.Format("2006-01-02 15:04:05+00"), pgx.Identifier{schema, "async_operations"}.Sanitize(), strings.Join(lits, ", ")))
	return err
}
