package recallcmp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
)

// AcceptedWindow is one line of testdata/temporal/accepted.jsonl: a (query, ref) pair whose Go window
// is accepted to differ from Python's, with the class and the deviation row that cover it.
type AcceptedWindow struct {
	Query     string `json:"query"`
	Ref       string `json:"ref"`
	Class     string `json:"class"`
	Deviation string `json:"deviation"`
}

// Accepted is the set of accepted (query, ref) pairs.
type Accepted struct {
	Lines []AcceptedWindow
	set   map[[2]string]bool
}

// LoadAccepted reads an accepted.jsonl; a missing file is an empty set.
func LoadAccepted(path string) (*Accepted, error) {
	a := &Accepted{set: map[[2]string]bool{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var w AcceptedWindow
		if err := json.Unmarshal(sc.Bytes(), &w); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if w.Class == "" || !deviationID.MatchString(w.Deviation) {
			return nil, fmt.Errorf("%s:%d: needs a class and a deviation id", path, n)
		}
		a.Lines = append(a.Lines, w)
		a.set[[2]string{w.Query, w.Ref}] = true
	}
	return a, sc.Err()
}

// Has reports whether (query, ref) is accepted.
func (a *Accepted) Has(query, ref string) bool { return a != nil && a.set[[2]string{query, ref}] }

// Temporal is the analyzer side of one request: the reference window (oracle temporal.analyze_staged
// with the request's ref) and the port's, and whether an accepted class covers the request: the pair
// is in accepted.jsonl, or the Chinese period rules decided it in Python (P3-D2).
type Temporal struct {
	Ran      bool     `json:"ran"`
	Ref      string   `json:"ref,omitempty"`
	PyWindow []string `json:"py_window"`
	GoWindow []string `json:"go_window"`
	Accepted bool     `json:"accepted,omitempty"`
	Chinese  bool     `json:"chinese,omitempty"`
}

// ExpectedDeviated reports whether the request belongs to the precomputed deviated list.
func (t *Temporal) ExpectedDeviated() bool { return t != nil && t.Ran && (t.Accepted || t.Chinese) }

// Classify returns whether the request is deviated (windows differ under an accepted class) and
// whether it is a temporal_diff (windows differ otherwise).
func (t *Temporal) Classify() (deviated, diff bool) {
	if t == nil || !t.Ran || slices.Equal(t.PyWindow, t.GoWindow) {
		return false, false
	}
	if t.Accepted || t.Chinese {
		return true, false
	}
	return false, true
}
