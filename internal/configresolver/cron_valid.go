package configresolver

// CronValid is croniter.is_valid(expr).
func CronValid(expr string) bool { return cronValid(expr) }
