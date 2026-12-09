package drivertest

import (
	"context"
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
)

// OpClockNow is the driver's own clock as an ISO string; hsrun reads it to see a clock change land.
const OpClockNow = "clock_now"

func init() {
	Register(OpClockNow, func(_ context.Context, e *Env, _ map[string]any) (any, error) {
		return IsoFormat(e.Clock.Now().UTC()), nil
	})
	Register("ensure_bank", func(ctx context.Context, e *Env, args map[string]any) (any, error) {
		id, err := String(args, "bank_id")
		if err != nil {
			return nil, err
		}
		return banks.New(e.Engine).EnsureBankExists(ctx, e.RC, id, e.Conn)
	})
}

// IsoFormat is Python's datetime.isoformat() of an aware UTC time.
func IsoFormat(t time.Time) string {
	if us := t.Nanosecond() / 1000; us != 0 {
		return t.Format("2006-01-02T15:04:05") + fmt.Sprintf(".%06d", us) + "+00:00"
	}
	return t.Format("2006-01-02T15:04:05") + "+00:00"
}

// String is the required string argument key.
func String(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing argument %s", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("argument %s: want a string, got %T", key, v)
	}
	return s, nil
}
