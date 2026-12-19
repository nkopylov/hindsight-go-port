// Package like makes text literal inside a LIKE/ILIKE pattern (db_utils.escape_like).
package like

import "strings"

var escaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

// Escape is text with its % and _ matching themselves; pair it with ESCAPE '!' in the SQL.
func Escape(text string) string { return escaper.Replace(text) }
