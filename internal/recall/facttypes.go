// Package recall answers recall requests (plan phase 3).
package recall

// DefaultFactTypes is the fact-type order of a recall request without types: the order CPython 3.12.3
// iterates the frozenset of valid types in under PYTHONHASHSEED=0 (P3-D5).
var DefaultFactTypes = []string{"experience", "world", "observation"}
