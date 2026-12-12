package server

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func pyStrip(s string) string { return pyfmt.Strip(s) }

func pyRepr(s string) string {
	r, err := pyfmt.Repr(s)
	if err != nil {
		return "'" + s + "'"
	}
	return r
}

// pyStrList is repr(sorted(names)).
func pyStrList(names []string) string {
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	parts := make([]string, len(sorted))
	for i, n := range sorted {
		parts[i] = pyRepr(n)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
