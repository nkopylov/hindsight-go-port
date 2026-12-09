// Package drivertest is the Go side of the engine driver `hsrun drive` (plan P2.21b): a steps file
// names engine operations, the Python driver (tools/pyoracle/drivers/retain.py) and this package
// execute them against their own engine on a fresh database, and hsrun compares the dumps, the
// proxy request log, the per-step SQL and the step results. An operation Go does not have yet
// answers not_implemented.
package drivertest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Harness operations: hsrun executes them itself, identically for both sides.
const (
	OpAdvanceClock = "advance_clock" // args {"by": "1h"} or {"to": "<time>"}
	OpSQL          = "sql"           // args {"sql": "..."} on the harness connection (fixtures)
	OpDump         = "dump"          // a dump only
	OpInvariants   = "invariants"    // harness/sql/invariants after quiescence; a failure fails the side
	OpTx           = "tx"            // calls inside one transaction of one connection
)

// HarnessOp reports whether hsrun executes op without the driver.
func HarnessOp(op string) bool {
	return op == OpAdvanceClock || op == OpSQL || op == OpDump || op == OpInvariants
}

// File is a steps file (testdata/drive/**/*.json).
type File struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Session is the recording session (scenario) name the proxy files requests under; default Name.
	Session string `json:"session,omitempty"`
	// T0 is the clock-file start; default the scenario default.
	T0 string `json:"t0,omitempty"`
	// Env overrides the profile's server env on both sides (an empty value removes the key).
	Env map[string]string `json:"env,omitempty"`
	// PyDriver is the Python driver script relative to the repository root; default
	// tools/pyoracle/drivers/retain.py.
	PyDriver string `json:"py_driver,omitempty"`
	// Faults are the hsreplay fault rules the session starts with on both sides.
	Faults json.RawMessage `json:"faults,omitempty"`
	Steps  []*Step         `json:"steps"`
}

// Step is one operation. Args values may carry tags: {"$var": name} is replaced by hsrun with a
// value captured earlier on the same side; {"$dt": iso}, {"$date": iso}, {"$uuid": s},
// {"$tuple": [...]} and {"$type": dotted, "fields": {...}} are decoded by the drivers.
type Step struct {
	Name string         `json:"name"`
	Op   string         `json:"op"`
	Args map[string]any `json:"args,omitempty"`
	// Tx runs a single dotted-function op inside a transaction.
	Tx bool `json:"tx,omitempty"`
	// Calls are the {op, args} of an OpTx step.
	Calls []Call `json:"calls,omitempty"`
	// Capture maps a variable name to a dotted path into the result ("" is the whole result).
	Capture map[string]string `json:"capture,omitempty"`
	// Dump takes a dump after the step.
	Dump bool `json:"dump,omitempty"`
	// Expect is the reference's status (ok, error, not_implemented; empty means ok): a Python side
	// answering otherwise fails its run. A step expected not_implemented is no comparison difference.
	Expect string `json:"expect,omitempty"`
}

// Call is one function call of an OpTx step.
type Call struct {
	Op   string         `json:"op"`
	Args map[string]any `json:"args,omitempty"`
}

var stepName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Load reads and validates a steps file.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &f, nil
}

// Validate checks names, ops and expectations.
func (f *File) Validate() error {
	if !stepName.MatchString(f.Name) {
		return fmt.Errorf("name %q: want [A-Za-z0-9._-]+", f.Name)
	}
	if len(f.Steps) == 0 {
		return errors.New("no steps")
	}
	seen := map[string]bool{}
	for i, s := range f.Steps {
		if !stepName.MatchString(s.Name) {
			return fmt.Errorf("step %d: name %q: want [A-Za-z0-9._-]+", i+1, s.Name)
		}
		if seen[s.Name] || s.Name == "final" || strings.HasPrefix(s.Name, "00-boot") {
			return fmt.Errorf("step %s: duplicate or reserved name", s.Name)
		}
		seen[s.Name] = true
		if s.Op == "" {
			return fmt.Errorf("step %s: no op", s.Name)
		}
		if (s.Op == OpTx) != (len(s.Calls) > 0) {
			return fmt.Errorf("step %s: calls go with op tx and only there", s.Name)
		}
		for _, c := range s.Calls {
			if !strings.Contains(c.Op, ".") {
				return fmt.Errorf("step %s: tx call %q is not a dotted function", s.Name, c.Op)
			}
		}
		if s.Tx && !strings.Contains(s.Op, ".") {
			return fmt.Errorf("step %s: tx applies to dotted function ops only", s.Name)
		}
		switch s.Expect {
		case "", StatusOK, StatusError, StatusNotImplemented:
		default:
			return fmt.Errorf("step %s: expect %q: want ok, error or not_implemented", s.Name, s.Expect)
		}
		if HarnessOp(s.Op) && len(s.Capture) > 0 {
			return fmt.Errorf("step %s: harness op %s captures nothing", s.Name, s.Op)
		}
	}
	return nil
}

// SessionName is the proxy session of the file.
func (f *File) SessionName() string {
	if f.Session != "" {
		return f.Session
	}
	return f.Name
}

// Substitute returns v with every {"$var": name} replaced by vars[name].
func Substitute(v any, vars map[string]any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 1 {
			if n, ok := x["$var"]; ok {
				name, _ := n.(string)
				val, ok := vars[name]
				if !ok {
					return nil, fmt.Errorf("no captured variable %q", name)
				}
				return val, nil
			}
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			s, err := Substitute(e, vars)
			if err != nil {
				return nil, err
			}
			out[k] = s
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			s, err := Substitute(e, vars)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return out, nil
	}
	return v, nil
}

// Extract follows a dotted path (object keys, list indexes) into a decoded JSON value.
func Extract(v any, path string) (any, error) {
	if path == "" {
		return v, nil
	}
	for _, seg := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			e, ok := x[seg]
			if !ok {
				return nil, fmt.Errorf("%s: no key %q", path, seg)
			}
			v = e
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(x) {
				return nil, fmt.Errorf("%s: index %q out of range (len %d)", path, seg, len(x))
			}
			v = x[i]
		default:
			return nil, fmt.Errorf("%s: %q is not inside an object or list", path, seg)
		}
	}
	return v, nil
}
