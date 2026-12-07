// Package graphview assembles the memory graph answer (nodes, edges, table rows) from the rows the
// store's graph view reads.
package graphview

import (
	"fmt"
	"iter"
	"sort"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// MaxEdges caps the stored links the store reads and each of the two edge budgets of Assemble.
const MaxEdges = 10_000

const entityNeighborsPerUnit = 10

// Unit is one memory node; ids are canonical UUID strings and a nil slice is a NULL array.
type Unit struct {
	ID              string
	Text            string
	EventDate       *time.Time
	Context         *string
	OccurredStart   *time.Time
	OccurredEnd     *time.Time
	MentionedAt     *time.Time
	DocumentID      *string
	ChunkID         *string
	FactType        string
	Tags            []string
	CreatedAt       *time.Time
	ProofCount      *int64
	SourceMemoryIDs []string
}

// Link is a memory-to-memory edge.
type Link struct {
	From, To, LinkType string
	Weight             float64
	EntityName         *string
}

// EntityRow is one entity posting of a unit.
type EntityRow struct {
	UnitID, EntityID, CanonicalName string
}

var linkStyle = map[string][2]string{
	"temporal": {"#00bcd4", "dashed"},
	"semantic": {"#ff69b4", "solid"},
	"entity":   {"#ffd700", "solid"},
}

type edgeKey struct{ from, to, linkType, entityName string }

func entityName(l Link) string {
	if l.EntityName == nil {
		return ""
	}
	return *l.EntityName
}

func iso(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(*t)
}

func joinOr(names []string, empty string) string {
	if len(names) == 0 {
		return empty
	}
	return strings.Join(names, ", ")
}

// Assemble builds the graph answer: {nodes, edges, table_rows, total_units, limit}. maxEdges is
// each edge budget (MaxEdges outside tests).
func Assemble(units []Unit, links []Link, entityRows []EntityRow, total, limit int64, maxEdges int) *pyjson.OrderedMap {
	unitIDs := make([]string, len(units))
	visible := make(map[string]bool, len(units))
	for i, u := range units {
		unitIDs[i] = u.ID
		visible[u.ID] = true
	}

	sourceToObservations := map[string][]string{}
	for _, u := range units {
		for _, src := range u.SourceMemoryIDs {
			sourceToObservations[src] = append(sourceToObservations[src], u.ID)
		}
	}

	entityMap := map[string][]string{}
	for _, r := range entityRows {
		entityMap[r.UnitID] = append(entityMap[r.UnitID], r.CanonicalName)
	}
	for _, u := range units {
		if _, ok := entityMap[u.ID]; len(u.SourceMemoryIDs) == 0 || ok {
			continue
		}
		var inherited []string
		seen := map[string]bool{}
		for _, src := range u.SourceMemoryIDs {
			for _, name := range entityMap[src] {
				if !seen[name] {
					seen[name] = true
					inherited = append(inherited, name)
				}
			}
		}
		if len(inherited) > 0 {
			entityMap[u.ID] = inherited
		}
	}

	stored := func(yield func(Link) bool) {
		for _, l := range links {
			if visible[l.From] && visible[l.To] && !yield(l) {
				return
			}
		}
		for _, l := range links {
			fromObs, toObs := sourceToObservations[l.From], sourceToObservations[l.To]
			if len(fromObs) > 0 && (visible[l.To] || len(toObs) > 0) {
				target := l.To
				if len(toObs) > 0 && !visible[l.To] {
					target = toObs[0]
				}
				for _, obs := range fromObs {
					if visible[target] && obs != target {
						c := l
						c.From, c.To = obs, target
						if !yield(c) {
							return
						}
					}
				}
			}
			if len(toObs) > 0 && visible[l.From] {
				for _, obs := range toObs {
					if l.From != obs {
						c := l
						c.From, c.To = l.From, obs
						if !yield(c) {
							return
						}
					}
				}
			}
		}
	}

	inferred := func(yield func(Link) bool) {
		seen := map[edgeKey]bool{}
		emit := func(l Link) bool {
			a, b := l.From, l.To
			if b < a {
				a, b = b, a
			}
			k := edgeKey{a, b, l.LinkType, entityName(l)}
			if seen[k] {
				return true
			}
			seen[k] = true
			return yield(l)
		}
		var srcOrder []string
		srcToObs := map[string][]string{}
		for _, u := range units {
			if u.FactType != "observation" {
				continue
			}
			for _, src := range u.SourceMemoryIDs {
				if _, ok := srcToObs[src]; !ok {
					srcOrder = append(srcOrder, src)
				}
				srcToObs[src] = append(srcToObs[src], u.ID)
			}
		}
		for _, src := range srcOrder {
			obs := srcToObs[src]
			for i := range obs {
				for _, b := range obs[i+1:] {
					if !emit(Link{From: obs[i], To: b, LinkType: "semantic", Weight: 1.0}) {
						return
					}
				}
			}
		}
		var names []string
		entityToUnits := map[string][]string{}
		for _, id := range unitIDs {
			for _, name := range entityMap[id] {
				if _, ok := entityToUnits[name]; !ok {
					names = append(names, name)
				}
				entityToUnits[name] = append(entityToUnits[name], id)
			}
		}
		sort.SliceStable(names, func(i, j int) bool { return len(entityToUnits[names[i]]) < len(entityToUnits[names[j]]) })
		for _, name := range names {
			ids := entityToUnits[name]
			n := len(ids)
			for i, a := range ids {
				for j := i + 1; j < min(i+1+entityNeighborsPerUnit, n); j++ {
					en := name
					if !emit(Link{From: a, To: ids[j], LinkType: "entity", Weight: 1.0, EntityName: &en}) {
						return
					}
				}
			}
		}
	}

	edges := []any{}
	seenEdges := map[edgeKey]bool{}
	addEdges := func(rows iter.Seq[Link]) {
		added := 0
		for l := range rows {
			if added >= maxEdges {
				return
			}
			k := edgeKey{l.From, l.To, l.LinkType, entityName(l)}
			if seenEdges[k] {
				continue
			}
			seenEdges[k] = true
			added++
			style, ok := linkStyle[l.LinkType]
			if !ok {
				style = [2]string{"#999999", "solid"}
			}
			data := pyjson.NewOrderedMap()
			data.Set("id", fmt.Sprintf("%s-%s-%s", l.From, l.To, l.LinkType))
			data.Set("source", l.From)
			data.Set("target", l.To)
			data.Set("linkType", l.LinkType)
			data.Set("weight", l.Weight)
			data.Set("entityName", k.entityName)
			data.Set("color", style[0])
			data.Set("lineStyle", style[1])
			edge := pyjson.NewOrderedMap()
			edge.Set("data", data)
			edges = append(edges, edge)
		}
	}
	addEdges(stored)
	addEdges(inferred)

	nodes := make([]any, len(units))
	tableRows := make([]any, len(units))
	for i, u := range units {
		entities := entityMap[u.ID]
		color := "#42a5f5"
		switch len(entities) {
		case 0:
			color = "#e0e0e0"
		case 1:
			color = "#90caf9"
		}
		label := u.Text
		if pyfmt.Len(u.Text) > 30 {
			label = pyfmt.Slice(u.Text, 0, 30) + "..."
		}
		date := ""
		if u.EventDate != nil {
			date = pyfmt.Isoformat(*u.EventDate)
		}
		context := ""
		if u.Context != nil {
			context = *u.Context
		}
		data := pyjson.NewOrderedMap()
		data.Set("id", u.ID)
		data.Set("label", label)
		data.Set("text", u.Text)
		data.Set("date", date)
		data.Set("context", context)
		data.Set("entities", joinOr(entities, "None"))
		data.Set("color", color)
		node := pyjson.NewOrderedMap()
		node.Set("data", data)
		nodes[i] = node

		tableContext := "N/A"
		if context != "" {
			tableContext = context
		}
		var tableDate any = "N/A"
		if u.EventDate != nil {
			s, _ := pyfmt.Strftime(*u.EventDate, "%Y-%m-%d %H:%M")
			tableDate = s
		}
		var chunkID, proofCount any
		if u.ChunkID != nil && *u.ChunkID != "" {
			chunkID = *u.ChunkID
		}
		if u.ProofCount != nil && *u.ProofCount != 0 {
			proofCount = *u.ProofCount
		}
		var documentID any
		if u.DocumentID != nil {
			documentID = *u.DocumentID
		}
		tags := make([]any, len(u.Tags))
		for j, t := range u.Tags {
			tags[j] = t
		}
		row := pyjson.NewOrderedMap()
		row.Set("id", u.ID)
		row.Set("text", u.Text)
		row.Set("context", tableContext)
		row.Set("occurred_start", iso(u.OccurredStart))
		row.Set("occurred_end", iso(u.OccurredEnd))
		row.Set("mentioned_at", iso(u.MentionedAt))
		row.Set("date", tableDate)
		row.Set("entities", joinOr(entities, "None"))
		row.Set("document_id", documentID)
		row.Set("chunk_id", chunkID)
		row.Set("fact_type", u.FactType)
		row.Set("tags", tags)
		row.Set("created_at", iso(u.CreatedAt))
		row.Set("proof_count", proofCount)
		tableRows[i] = row
	}

	out := pyjson.NewOrderedMap()
	out.Set("nodes", nodes)
	out.Set("edges", edges)
	out.Set("table_rows", tableRows)
	out.Set("total_units", total)
	out.Set("limit", limit)
	return out
}
