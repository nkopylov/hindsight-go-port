package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/specdiff"
)

var opMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

type spec struct {
	ops     map[string]any // "METHOD /path" → operation
	schemas map[string]any // component schema name → schema
}

func parseSpec(b []byte) (*spec, error) {
	s := &spec{ops: map[string]any{}, schemas: map[string]any{}}
	if b == nil {
		return s, nil
	}
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	for p, item := range doc.Paths {
		for _, m := range opMethods {
			if op, ok := item[m]; ok {
				s.ops[strings.ToUpper(m)+" "+p] = op
			}
		}
	}
	s.schemas = doc.Components.Schemas
	return s, nil
}

func canon(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

const schemaRefPrefix = "#/components/schemas/"

// refs collects the component schemas a value reaches, transitively.
func (s *spec) refs(v any, seen map[string]bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if r, ok := x.(string); ok && k == "$ref" && strings.HasPrefix(r, schemaRefPrefix) {
				name := strings.TrimPrefix(r, schemaRefPrefix)
				if !seen[name] {
					seen[name] = true
					s.refs(s.schemas[name], seen)
				}
				continue
			}
			s.refs(x, seen)
		}
	case []any:
		for _, x := range t {
			s.refs(x, seen)
		}
	}
}

// OpChange is one operation the spec change touches.
type OpChange struct {
	Op          string   `json:"op"`
	Change      string   `json:"change"` // added, removed, changed, schemas
	Schemas     []string `json:"schemas,omitempty"`
	RouteStatus string   `json:"route_status"` // docs/routes.tsv status, "" when the route is not in the table
	Proposal    string   `json:"proposal"`
}

// SpecDiff is the structural change of openapi.json.
type SpecDiff struct {
	Ops            []OpChange `json:"ops"`
	AddedSchemas   []string   `json:"added_schemas"`
	RemovedSchemas []string   `json:"removed_schemas"`
	ChangedSchemas []string   `json:"changed_schemas"`
	Proposal       string     `json:"proposal"`
}

// routeStatus finds an operation's status in docs/routes.tsv.
func routeStatus(routes []specdiff.Route, op string) string {
	method, p, _ := strings.Cut(op, " ")
	for _, r := range routes {
		if specdiff.SpecPath(r.Path) == p && slices.Contains(r.Methods, method) {
			return r.Status
		}
	}
	return ""
}

func opProposal(status string) string {
	switch status {
	case "":
		return proposalDefer
	case "deferred-404", "gone-410":
		return proposalSkip
	default:
		return proposalPort
	}
}

func diffSpecs(a, b []byte, routes []specdiff.Route) (*SpecDiff, error) {
	sa, err := parseSpec(a)
	if err != nil {
		return nil, fmt.Errorf("openapi at from: %w", err)
	}
	sb, err := parseSpec(b)
	if err != nil {
		return nil, fmt.Errorf("openapi at to: %w", err)
	}
	d := &SpecDiff{}
	changed := map[string]bool{}
	for n, x := range sb.schemas {
		y, ok := sa.schemas[n]
		switch {
		case !ok:
			d.AddedSchemas = append(d.AddedSchemas, n)
			changed[n] = true
		case !bytes.Equal(canon(x), canon(y)):
			d.ChangedSchemas = append(d.ChangedSchemas, n)
			changed[n] = true
		}
	}
	for n := range sa.schemas {
		if _, ok := sb.schemas[n]; !ok {
			d.RemovedSchemas = append(d.RemovedSchemas, n)
			changed[n] = true
		}
	}
	keys := map[string]bool{}
	for k := range sa.ops {
		keys[k] = true
	}
	for k := range sb.ops {
		keys[k] = true
	}
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range keys {
			if !yield(k) {
				return
			}
		}
	}) {
		x, inB := sb.ops[k]
		y, inA := sa.ops[k]
		c := OpChange{Op: k}
		switch {
		case !inA:
			c.Change = "added"
		case !inB:
			c.Change = "removed"
		case !bytes.Equal(canon(x), canon(y)):
			c.Change = "changed"
		}
		reach := map[string]bool{}
		if inB {
			sb.refs(x, reach)
		}
		if inA {
			sa.refs(y, reach)
		}
		for n := range reach {
			if changed[n] {
				c.Schemas = append(c.Schemas, n)
			}
		}
		slices.Sort(c.Schemas)
		if c.Change == "" {
			if len(c.Schemas) == 0 {
				continue
			}
			c.Change = "schemas"
		}
		c.RouteStatus = routeStatus(routes, k)
		c.Proposal = opProposal(c.RouteStatus)
		d.Ops = append(d.Ops, c)
	}
	for _, s := range [][]string{d.AddedSchemas, d.RemovedSchemas, d.ChangedSchemas} {
		slices.Sort(s)
	}
	d.Proposal = proposalSkip
	for _, c := range d.Ops {
		d.Proposal = stronger(d.Proposal, c.Proposal)
	}
	return d, nil
}
