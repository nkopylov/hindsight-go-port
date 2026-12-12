package maintenance

import "context"

// runScheduledRefresh is the scheduled mental-model refresh; it does nothing until the cron
// job lands (P4.13).
func (l *Loop) runScheduledRefresh(context.Context) error { return nil }
