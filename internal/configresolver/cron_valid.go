package configresolver

// CronValid reports whether expr is a valid cron expression.
func CronValid(expr string) bool { return cronValid(expr) }
