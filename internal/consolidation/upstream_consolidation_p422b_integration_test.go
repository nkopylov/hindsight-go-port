//go:build integration

package consolidation_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/graphview"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func (s *stack) recallFacts(bankID, query string, factTypes []string, tagList []string, match tags.Match, trace bool) *pipeline.Result {
	s.t.Helper()
	r, err := s.recall.Recall(context.Background(), pipeline.Request{RC: s.rc, BankID: bankID, Query: query, Budget: "mid",
		MaxTokens: 4096, FactTypes: factTypes, Tags: tagList, TagsMatch: match, MaxEntityTokens: 500, MaxChunkTokens: 8192,
		MaxSourceFactsTokens: 4096, MaxSourceFactsTokensPerObservation: -1, Trace: trace})
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

func hasTag(r obsRow, tag string) bool { return slices.Contains(r.Tags, tag) }

// TestConsolidationIntegrationUpstream ports test_consolidation.py::TestConsolidationIntegration
// (the three hs_llm_core judge tests are skipped in the TSV).
func TestConsolidationIntegrationUpstream(t *testing.T) {
	s := newStack(t)
	t.Run("CreatesObservationAfterRetain", func(t *testing.T) {
		b := s.bank("test-consolidation")
		s.retainSync(b, "Peter loves hiking in the mountains every weekend.")
		obs := s.observations(b)
		fatalIf(t, len(obs) < 1, "consolidation must create at least one observation")
		fatalIf(t, obs[0].ProofCount < 1, "proof_count %d", obs[0].ProofCount)
	})
	t.Run("ProcessesMultipleMemories", func(t *testing.T) {
		b := s.bank("test-consolidation-multi")
		s.retainSync(b, "Peter enjoys hiking on mountain trails.")
		s.retainSync(b, "Peter went hiking in the Alps last weekend and loved it.")
		obs := s.observations(b)
		fatalIf(t, len(obs) < 1, "consolidation must create observations from retained memories")
		for _, o := range obs {
			fatalIf(t, o.Text == "" || o.ProofCount < 1, "observation %+v", o)
		}
	})
	t.Run("NoNewMemories", func(t *testing.T) {
		b := s.bank("test-consolidation-empty")
		out := s.run(b, nil)
		fatalIf(t, get(out, "status") != "no_new_memories" || num(out, "memories_processed") != 0, "result %v", out)
	})
	t.Run("RespectsLastConsolidatedAt", func(t *testing.T) {
		b := s.bank("test-consolidation-timestamp")
		s.retainSync(b, "Alice works at a technology company.")
		out := s.run(b, nil)
		fatalIf(t, get(out, "status") != "no_new_memories" || num(out, "memories_processed") != 0, "result %v", out)
		s.retainSync(b, "Alice got promoted to senior engineer.")
		out = s.run(b, nil)
		fatalIf(t, get(out, "status") != "no_new_memories", "result %v", out)
	})
	t.Run("CopiesEntityLinks", func(t *testing.T) {
		b := s.bank("test-consolidation-entities")
		s.retainSync(b, "John Smith is the CEO of Acme Corporation.")
		obs := s.observations(b)
		fatalIf(t, len(obs) == 0, "consolidation must create an observation")
		detail, err := memories.New(s.e, s.bs).Get(context.Background(), s.rc, b, obs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		fatalIf(t, get(detail, "entities") == nil, "observation detail without entities: %v", detail)
	})
	t.Run("ObservationsIncludedInRecall", func(t *testing.T) {
		b := s.bank("test-consolidation-recall")
		s.retainSync(b, "Sarah is an expert Python programmer who specializes in machine learning.")
		s.recallFacts(b, "What does Sarah do?", []string{"world", "experience", "observation"}, nil, "", false)
	})
	t.Run("UsesSourceMemoryIDs", func(t *testing.T) {
		b := s.bank("test-consolidation-links")
		s.retainSync(b, "Maria works as a software engineer at Microsoft.")
		obs := s.observations(b)
		fatalIf(t, len(obs) == 0, "consolidation must create an observation")
		fatalIf(t, len(obs[0].Sources) == 0, "observation should have at least one source memory")
		src := obs[0].Sources[0]
		fatalIf(t, s.count(`SELECT count(*) FROM `+s.table("memory_units")+` WHERE id = $1 AND fact_type IN ('world', 'experience')`,
			src) != 1, "the source must be a fact")
		fatalIf(t, s.count(`SELECT count(*) FROM `+s.table("memory_links")+` WHERE (from_unit_id = $1 AND to_unit_id = $2)
            OR (from_unit_id = $2 AND to_unit_id = $1)`, src, obs[0].ID) != 0, "no memory_links between observation and source")
	})
}

// test_consolidation.py::TestConsolidationDisabled::test_consolidation_returns_disabled_status
func TestConsolidationDisabledUpstream(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-consolidation-disabled")
	s.setBankConfig(b, "enable_observations", false)
	out := s.run(b, nil)
	fatalIf(t, get(out, "status") != "disabled" || get(out, "bank_id") != b, "result %v", out)
}

// TestRecallObservationFactTypeUpstream ports test_consolidation.py::TestRecallObservationFactType.
func TestRecallObservationFactTypeUpstream(t *testing.T) {
	s := newStack(t)
	t.Run("RecallWithObservationFactType", func(t *testing.T) {
		b := s.bank("test-recall-obs-type")
		s.retainSync(b, "Alex is a data scientist who specializes in deep learning and neural networks.")
		r := s.recallFacts(b, "What does Alex do?", []string{"observation"}, nil, "", false)
		for _, f := range r.Facts {
			fatalIf(t, f.ID == "" || f.Text == "" || f.FactType != "observation", "fact %+v", f.RetrievalResult)
		}
	})
	t.Run("RecallWithMixedFactTypesIncludingObservation", func(t *testing.T) {
		b := s.bank("test-recall-mixed-types")
		s.retainSync(b, "Jordan is a professional musician who plays guitar in a rock band.")
		s.recallFacts(b, "What does Jordan do?", []string{"world", "experience", "observation"}, nil, "", true)
	})
	t.Run("RecallObservationOnlyWithTrace", func(t *testing.T) {
		b := s.bank("test-recall-obs-trace")
		s.retainSync(b, "Chris works as a product manager at a startup focused on AI applications.")
		s.recallFacts(b, "Where does Chris work?", []string{"observation"}, nil, "", true)
	})
}

// TestConsolidationTagRoutingUpstream ports test_consolidation.py::TestConsolidationTagRouting.
// Python runs the class on a real model; here the MockLLM answers (one observation per fact) and
// the assertions, which are structural, are the same.
func TestConsolidationTagRoutingUpstream(t *testing.T) {
	s := newStack(t)
	retainTagged := func(b, content string, tagList []string) {
		s.retainItemsSync(b, tagList, item(content, nil, nil))
	}
	t.Run("SameScopeUpdatesObservation", func(t *testing.T) {
		b := s.bank("test-tag-same-scope")
		existing := ""
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return nil, nil
			}
			idList, _ := batchFacts(msgs)
			if existing == "" {
				return factAnswer([]create{{text: "Alice likes coffee.", sources: idList}}, nil, nil), nil
			}
			return factAnswer(nil, []update{{text: "Alice likes coffee, espresso most of all.", obsID: existing, sources: idList}}, nil), nil
		})
		defer s.setLLM(nil)
		retainTagged(b, "Alice likes coffee.", []string{"alice"})
		before := s.observations(b)
		if len(before) > 0 {
			existing = before[0].ID
		}
		if len(before) > 0 {
			fatalIf(t, !hasTag(before[0], "alice"), "expected the alice tag, got %v", before[0].Tags)
		}
		retainTagged(b, "Alice prefers espresso over regular coffee.", []string{"alice"})
		after := s.observations(b)
		fatalIf(t, len(after) > len(before)+1, "before %d after %d", len(before), len(after))
		for _, o := range after {
			low := strings.ToLower(o.Text)
			if strings.Contains(low, "coffee") || strings.Contains(low, "espresso") {
				fatalIf(t, !hasTag(o, "alice"), "updated observation should keep 'alice': %q", o.Text)
			}
		}
	})
	t.Run("ScopedFactUpdatesGlobalObservation", func(t *testing.T) {
		b := s.bank("test-tag-global-absorb")
		s.retainSync(b, "Pizza is a popular Italian food.")
		before := s.observations(b)
		if len(before) > 0 {
			fatalIf(t, len(before[0].Tags) != 0, "expected an untagged observation, got %v", before[0].Tags)
		}
		retainTagged(b, "Pizza originated in Naples.", []string{"history"})
		after := s.observations(b)
		fatalIf(t, len(after) < 1, "expected at least one observation")
	})
	t.Run("CrossScopeCreatesUntagged", func(t *testing.T) {
		b := s.bank("test-tag-cross-scope")
		retainTagged(b, "Alice recommends the Thai restaurant on Main Street.", []string{"alice"})
		retainTagged(b, "Bob visited the Thai restaurant on Main Street and loved it.", []string{"bob"})
		for _, o := range s.observations(b) {
			fatalIf(t, hasTag(o, "alice") && hasTag(o, "bob"), "scopes merged into one observation: %+v", o)
		}
	})
	t.Run("NoMatchCreatesWithFactTags", func(t *testing.T) {
		b := s.bank("test-tag-new-scoped")
		retainTagged(b, "Project X uses Python for its backend services.", []string{"project_x"})
		obs := s.observations(b)
		fatalIf(t, len(obs) < 1, "expected observation to be created")
		fatalIf(t, !hasTag(obs[0], "project_x"), "observation should have 'project_x', got %v", obs[0].Tags)
	})
	t.Run("UntaggedFactCanUpdateScopedObservation", func(t *testing.T) {
		b := s.bank("test-tag-untagged-update")
		retainTagged(b, "Alice works on machine learning projects.", []string{"alice"})
		s.retainSync(b, "Machine learning involves training neural networks.")
		for _, o := range s.observations(b) {
			fatalIf(t, o.Text == "", "observation without text")
		}
	})
	t.Run("TagFilteringInRecall", func(t *testing.T) {
		b := s.bank("test-tag-recall-filter")
		retainTagged(b, "Alice works as a software engineer.", []string{"alice"})
		retainTagged(b, "Bob works as a product manager.", []string{"bob"})
		r := s.recallFacts(b, "What does everyone do for work?", []string{"world", "experience", "observation"},
			[]string{"alice"}, tags.AnyStrict, false)
		for _, f := range r.Facts {
			if f.FactType == "observation" {
				fatalIf(t, slices.Contains(f.Tags, "bob"), "recall with tags=['alice'] returned bob's observation %q", f.Text)
			}
		}
	})
	t.Run("MultipleActionsFromSingleFact", func(t *testing.T) {
		b := s.bank("test-tag-multi-action")
		s.retainSync(b, "Coffee is a popular beverage worldwide.")
		retainTagged(b, "Alice drinks coffee every morning.", []string{"alice"})
		retainTagged(b, "Alice switched to decaf coffee for health reasons.", []string{"alice"})
		after := s.observations(b)
		fatalIf(t, len(after) < 1, "expected at least one observation")
		for _, o := range after {
			fatalIf(t, o.Text == "", "observation without text")
		}
	})
	t.Run("ConsolidationInheritsDatesFromSourceMemory", func(t *testing.T) {
		b := s.bank("test-consolidation-dates")
		past := time.Date(2023, 6, 15, 10, 30, 0, 0, time.UTC)
		s.exec(`INSERT INTO `+s.table("memory_units")+` (id, bank_id, text, fact_type, occurred_start, event_date, created_at)
            VALUES (gen_random_uuid(), $1, $2, 'experience', $3, $3, now())`, b,
			"Sarah went to Paris for vacation and loved the Eiffel Tower.", past)
		out := s.run(b, nil)
		fatalIf(t, get(out, "status") != "completed" || num(out, "memories_processed") < 1, "result %v", out)
		obs := s.observations(b)
		fatalIf(t, len(obs) == 0, "consolidation must create an observation")
		o := obs[0]
		fatalIf(t, o.OccStart == nil || o.EventDate == nil, "observation without occurred_start/event_date: %+v", o)
		y, m, d := o.OccStart.UTC().Date()
		fatalIf(t, y != 2023 || m != 6 || d != 15, "occurred_start %v, want the source's 2023-06-15", o.OccStart)
	})
	t.Run("ObservationTemporalRangeExpandsOnUpdate", func(t *testing.T) {
		b := s.bank("test-consolidation-temporal-range")
		earlyStart := time.Date(2023, 6, 1, 10, 0, 0, 0, time.UTC)
		earlyEnd := time.Date(2023, 6, 15, 18, 0, 0, 0, time.UTC)
		lateStart := time.Date(2024, 1, 10, 9, 0, 0, 0, time.UTC)
		lateEnd := time.Date(2024, 1, 20, 17, 0, 0, 0, time.UTC)
		ins := func(text string, start, end time.Time) {
			s.exec(`INSERT INTO `+s.table("memory_units")+` (id, bank_id, text, fact_type, occurred_start, occurred_end, event_date, created_at)
                VALUES (gen_random_uuid(), $1, $2, 'experience', $3, $4, $3, now())`, b, text, start, end)
		}
		var existing string
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return nil, nil
			}
			idList, text := batchFacts(msgs)
			if existing == "" {
				return factAnswer([]create{{text: "Observation about " + text[idList[0]], sources: idList[:1]}}, nil, nil), nil
			}
			return factAnswer(nil, []update{{text: "Tom learned Python in 2023 and was certified in January 2024.",
				obsID: existing, sources: idList[:1]}}, nil), nil
		})
		defer s.setLLM(nil)
		ins("Tom started learning Python programming in summer 2023.", earlyStart, earlyEnd)
		fatalIf(t, get(s.run(b, nil), "status") != "completed", "first run did not complete")
		first := s.observations(b)
		fatalIf(t, len(first) != 1 || first[0].OccStart.Year() != 2023 || first[0].OccEnd.Year() != 2023, "after first run %+v", first)
		existing = first[0].ID
		ins("Tom completed his Python certification in January 2024.", lateStart, lateEnd)
		fatalIf(t, get(s.run(b, nil), "status") != "completed", "second run did not complete")
		second := s.observations(b)
		fatalIf(t, len(second) != 1 || second[0].ProofCount < 2, "after update %+v", second)
		o := second[0]
		fatalIf(t, o.OccStart.UTC().Year() != 2023 || o.OccStart.UTC().Month() != 6, "occurred_start %v should stay earliest", o.OccStart)
		fatalIf(t, o.OccEnd.UTC().Year() != 2024 || o.OccEnd.UTC().Month() != 1, "occurred_end %v should become latest", o.OccEnd)
	})
}

// TestObservationDrillDownUpstream ports test_consolidation.py::TestObservationDrillDown.
func TestObservationDrillDownUpstream(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	t.Run("SearchObservationsReturnsSourceMemoryIDs", func(t *testing.T) {
		b := s.bank("test-obs-drilldown")
		s.retainSync(b, "Sarah works at TechCorp as a senior software engineer since March 2020.")
		s.retainSync(b, "Sarah's employee ID at TechCorp is EMP-12345.")
		o := tools.DefaultObservationsOptions()
		o.SourceFactsMaxTokens = 5000
		res, err := s.tools.SearchObservations(ctx, s.rc, b, "Sarah TechCorp", o)
		if err != nil {
			t.Fatal(err)
		}
		fatalIf(t, num(res, "count") <= 0, "expected at least one observation: %v", res)
		first := get(res, "observations").([]any)[0].(*pyjson.OrderedMap)
		srcAny, ok := first.Get("source_fact_ids")
		fatalIf(t, !ok, "observation should have source_fact_ids: %v", first)
		var srcIDs []string
		for _, v := range srcAny.([]any) {
			srcIDs = append(srcIDs, v.(string))
		}
		if len(srcIDs) == 0 {
			return
		}
		var expanded *pyjson.OrderedMap
		s.withConn(func(c *tx.Conn) {
			expanded, err = s.tools.Expand(ctx, c, b, srcIDs[:min(2, len(srcIDs))], "chunk", nil, tags.Any, nil)
		})
		if err != nil {
			t.Fatal(err)
		}
		results, _ := get(expanded, "results").([]any)
		fatalIf(t, len(results) == 0, "expand should return source memories: %v", expanded)
		var all []string
		for _, r := range results {
			if m, ok := r.(*pyjson.OrderedMap).Get("memory"); ok {
				all = append(all, get(m.(*pyjson.OrderedMap), "text").(string))
			}
		}
		joined := strings.Join(all, " ")
		fatalIf(t, !strings.Contains(joined, "Sarah") && !strings.Contains(joined, "TechCorp"), "expanded %q", joined)
	})
	t.Run("ObservationSourceIDsMatchContributingMemories", func(t *testing.T) {
		b := s.bank("test-obs-source-ids")
		s.retainSync(b, "Project Phoenix was started by the engineering team in January 2024.")
		s.retainSync(b, "Project Phoenix achieved 99.9% uptime in its first quarter.")
		obs := s.observations(b)
		fatalIf(t, len(obs) == 0, "consolidation must create observations")
		var all []string
		for _, o := range obs {
			all = append(all, o.Sources...)
		}
		fatalIf(t, len(all) == 0, "observations must have source_memory_ids")
		n := s.count(`SELECT count(*) FROM `+s.table("memory_units")+` WHERE bank_id = $1 AND fact_type IN ('world', 'experience')
            AND id::text = ANY($2) AND lower(text) LIKE '%phoenix%'`, b, all)
		fatalIf(t, n < 1, "source memories should contain the original content")
	})
}

func (s *stack) createMentalModel(bankID, name, query, content string, trigger *pyjson.OrderedMap) *mentalmodels.Row {
	s.t.Helper()
	id := ""
	in := mentalmodels.Create{Name: name, SourceQuery: query, Content: content, Tags: []string{}, Trigger: trigger}
	if trigger != nil {
		id = strings.ReplaceAll(strings.ToLower(name), " ", "-")
		in.ID = &id
	}
	row, err := s.mm.Create(context.Background(), s.rc, bankID, in)
	if err != nil {
		s.t.Fatal(err)
	}
	return row
}

func (s *stack) searchMentalModels(bankID, query string) *pyjson.OrderedMap {
	s.t.Helper()
	vec, err := s.emb.Embed(context.Background(), []string{query}, embeddings.Query)
	if err != nil {
		s.t.Fatal(err)
	}
	var out *pyjson.OrderedMap
	s.withConn(func(c *tx.Conn) {
		out, err = s.tools.SearchMentalModels(context.Background(), c, bankID, query, vec[0], tools.DefaultMentalModelsOptions())
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *stack) searchObservations(bankID, query string) *pyjson.OrderedMap {
	s.t.Helper()
	o := tools.DefaultObservationsOptions()
	o.MaxTokens = 5000
	out, err := s.tools.SearchObservations(context.Background(), s.rc, bankID, query, o)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func firstOf(m *pyjson.OrderedMap, list string) *pyjson.OrderedMap {
	l, _ := get(m, list).([]any)
	if len(l) == 0 {
		return nil
	}
	return l[0].(*pyjson.OrderedMap)
}

// TestHierarchicalRetrievalUpstream ports test_consolidation.py::TestHierarchicalRetrieval.
func TestHierarchicalRetrievalUpstream(t *testing.T) {
	s := newStack(t)
	t.Run("MentalModelTakesPriorityOverObservation", func(t *testing.T) {
		b := s.bank("test-hierarchy")
		s.retainSync(b, "John's favorite color is blue and he likes painting.")
		fatalIf(t, len(s.observations(b)) < 1, "consolidation should have created an observation")
		s.createMentalModel(b, "John's Preferences", "What are John's preferences?",
			"John is an artist who loves the color blue. He has been painting for 10 years and prefers watercolors.", nil)
		mm := s.searchMentalModels(b, "What does John like?")
		fatalIf(t, num(mm, "count") < 1, "mental model should be found: %v", mm)
		found, _ := get(firstOf(mm, "mental_models"), "content").(string)
		fatalIf(t, !strings.Contains(found, "John") && !strings.Contains(found, "blue"), "content %q", found)
		obs := s.searchObservations(b, "What does John like?")
		fatalIf(t, num(obs, "count") < 1, "observation should also be found: %v", obs)
		fatalIf(t, !strings.Contains(found, "watercolors") && !strings.Contains(found, "10 years"), "content %q", found)
	})
	t.Run("FallbackToObservationWhenNoMentalModel", func(t *testing.T) {
		b := s.bank("test-hierarchy-fallback")
		s.retainSync(b, "Sarah works at Google as a software engineer.")
		mm := s.searchMentalModels(b, "Where does Sarah work?")
		fatalIf(t, num(mm, "count") != 0, "no mental models should exist: %v", mm)
		obs := s.searchObservations(b, "Where does Sarah work?")
		fatalIf(t, num(obs, "count") < 1, "observation should be found: %v", obs)
		text := strings.ToLower(get(firstOf(obs, "observations"), "text").(string))
		fatalIf(t, !strings.Contains(text, "sarah") && !strings.Contains(text, "google"), "observation %q", text)
	})
	t.Run("FallbackToRecallForFreshData", func(t *testing.T) {
		b := s.bank("test-hierarchy-recall")
		s.retainSync(b, "The quarterly revenue was $1.5M in Q3 2024.")
		s.retainSync(b, "The quarterly revenue was $2.1M in Q4 2024.")
		res, err := s.tools.Recall(context.Background(), s.rc, b, "What was the quarterly revenue?", tools.DefaultRecallOptions())
		if err != nil {
			t.Fatal(err)
		}
		mems, _ := get(res, "memories").([]any)
		fatalIf(t, len(mems) < 1, "recall should find the raw facts: %v", res)
		var all []string
		for _, m := range mems {
			all = append(all, get(m.(*pyjson.OrderedMap), "text").(string))
		}
		joined := strings.Join(all, " ")
		fatalIf(t, !strings.Contains(joined, "$1.5M") && !strings.Contains(joined, "$1.5 million") &&
			!strings.Contains(joined, "$2.1M") && !strings.Contains(joined, "$2.1 million"), "recall %q", joined)
	})
}

// TestMentalModelRefreshAfterConsolidationUpstream ports the parts of
// test_consolidation.py::TestMentalModelRefreshAfterConsolidation that do not need the phase-5
// refresh (the triggered refresh itself stays `port` in the TSV).
func TestMentalModelRefreshAfterConsolidationUpstream(t *testing.T) {
	s := newStack(t)
	t.Run("MentalModelWithoutTriggerIsNotRefreshed", func(t *testing.T) {
		b := s.bank("test-mm-no-refresh")
		row := s.createMentalModel(b, "Static Knowledge", "What is the company mission?", "Our mission is to build great software.", nil)
		read := func() (string, string) {
			var at, content string
			s.withConn(func(c *tx.Conn) {
				if err := c.QueryRow(context.Background(), `SELECT COALESCE(last_refreshed_at::text, ''), content FROM `+
					s.table("mental_models")+` WHERE id = $1 AND bank_id = $2`, row.ID, b).Scan(&at, &content); err != nil {
					t.Fatal(err)
				}
			})
			return at, content
		}
		at0, c0 := read()
		s.retainSync(b, "We launched a new product feature today.")
		at1, c1 := read()
		fatalIf(t, at0 != at1 || c0 != c1, "model refreshed: %q/%q -> %q/%q", at0, c0, at1, c1)
	})
	t.Run("GraphEndpointObservationsInheritLinksAndEntities", func(t *testing.T) {
		b := s.bank("test-graph-obs")
		s.retainSync(b, "Alice works at Google as a software engineer.")
		s.retainSync(b, "Bob also works at Google in the sales department.")
		g, err := graphview.New(s.e, s.bs).Get(context.Background(), s.rc, pg.GraphQuery{BankID: b, FactType: "observation", Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		fatalIf(t, num(g, "total_units") <= 0, "should have observations: %v", g)
		nodes, _ := get(g, "nodes").([]any)
		fatalIf(t, len(nodes) == 0, "should have observation nodes")
		rows, _ := get(g, "table_rows").([]any)
		visible := map[string]bool{}
		var ents []string
		for _, r := range rows {
			row := r.(*pyjson.OrderedMap)
			fatalIf(t, get(row, "fact_type") != "observation", "non-observation node %v", row)
			visible[get(row, "id").(string)] = true
			if e, _ := get(row, "entities").(string); e != "" && e != "None" {
				ents = append(ents, e)
			}
		}
		edges, _ := get(g, "edges").([]any)
		if len(nodes) > 1 {
			fatalIf(t, len(edges) == 0, "observations should inherit edges from their sources (%d nodes)", len(nodes))
			for _, e := range edges {
				data := get(e.(*pyjson.OrderedMap), "data").(*pyjson.OrderedMap)
				lt := get(data, "linkType").(string)
				fatalIf(t, lt != "semantic" && lt != "temporal" && lt != "entity", "link type %q", lt)
				fatalIf(t, !visible[get(data, "source").(string)] || !visible[get(data, "target").(string)], "edge to an invisible node %v", data)
			}
		}
		fatalIf(t, len(ents) == 0, "observations should inherit entities from source memories")
		all := strings.Join(ents, " ")
		fatalIf(t, !strings.Contains(all, "Alice") && !strings.Contains(all, "Bob") && !strings.Contains(all, "Google"), "entities %q", all)
	})
}

// test_consolidation.py::test_consolidation_with_observations_mission
func TestConsolidationWithObservationsMission(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_OBSERVATIONS_MISSION=Observations are summaries of programming language usage patterns.")
	b := s.bank("test-obs-spec")
	l := s.setLLM(nil)
	s.retainSync(b, "Alice uses Python for data analysis and loves its simplicity.")
	fatalIf(t, l.scopeCalls("consolidation") == 0, "consolidation did not run")
	for _, c := range l.calls {
		if c.Scope == "consolidation" {
			fatalIf(t, !strings.Contains(userPrompt(c.Messages), "Observations are summaries of programming language usage patterns."),
				"the mission is not in the batch input")
		}
	}
	s.observations(b)
}

// TestObservationScopesUpstream ports test_consolidation.py::test_observation_scopes_*.
func TestObservationScopesUpstream(t *testing.T) {
	s := newStack(t)
	const content = "Alice, a student, worked hard in the lesson with teacher Ben."
	both := []string{"user:alice", "teacher:ben"}
	classify := func(b string) (aliceOnly, benOnly, combined int, n int) {
		obs := s.observations(b)
		for _, o := range obs {
			a, bn := hasTag(o, "user:alice"), hasTag(o, "teacher:ben")
			switch {
			case a && bn:
				combined++
			case a:
				aliceOnly++
			case bn:
				benOnly++
			}
		}
		return aliceOnly, benOnly, combined, len(obs)
	}
	t.Run("ExplicitMultiPass", func(t *testing.T) {
		b := s.bank("test-obs-scopes-explicit")
		s.retainItemsSync(b, nil, item(content, nil, []any{[]any{"user:alice"}, []any{"teacher:ben"}}))
		a, bn, c, n := classify(b)
		fatalIf(t, n < 2 || a == 0 || bn == 0 || c != 0, "alice-only %d ben-only %d both %d of %d", a, bn, c, n)
	})
	t.Run("PerTag", func(t *testing.T) {
		b := s.bank("test-obs-scopes-pertag")
		s.retainItemsSync(b, nil, item(content, both, "per_tag"))
		a, bn, _, n := classify(b)
		fatalIf(t, n < 2 || a == 0 || bn == 0, "alice-only %d ben-only %d of %d", a, bn, n)
	})
	t.Run("Combined", func(t *testing.T) {
		b := s.bank("test-obs-scopes-combined")
		s.retainItemsSync(b, nil, item(content, both, "combined"))
		a, bn, c, n := classify(b)
		fatalIf(t, n < 1 || c == 0 || a != 0 || bn != 0, "alice-only %d ben-only %d both %d of %d", a, bn, c, n)
	})
	t.Run("AllCombinations", func(t *testing.T) {
		b := s.bank("test-obs-scopes-allcombos")
		s.retainItemsSync(b, nil, item(content, both, "all_combinations"))
		a, bn, c, n := classify(b)
		fatalIf(t, n < 3 || a == 0 || bn == 0 || c == 0, "alice-only %d ben-only %d both %d of %d", a, bn, c, n)
	})
}

// TestConsolidationSourceFactsConfigUpstream ports
// test_consolidation.py::TestConsolidationSourceFactsConfig: the related-observation recall of a
// batch carries the source-facts limits of the bank configuration, and a recall handed its query
// vector does not embed the query again.
func TestConsolidationSourceFactsConfigUpstream(t *testing.T) {
	s := newStack(t)
	limits := func(t *testing.T, total, perObs int) {
		b := s.bank("test-sf-config")
		s.setBankConfig(b, "consolidation_source_facts_max_tokens", int64(total),
			"consolidation_source_facts_max_tokens_per_observation", int64(perObs))
		s.insert(b, "test query", nil)
		var mu sync.Mutex
		var got []pipeline.Request
		s.onRecall = func(_ context.Context, r pipeline.Request) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, r)
			return nil
		}
		defer func() { s.onRecall = nil }()
		s.run(b, nil)
		fatalIf(t, len(got) != 1, "%d recalls", len(got))
		fatalIf(t, got[0].MaxSourceFactsTokens != total || got[0].MaxSourceFactsTokensPerObservation != perObs,
			"recall limits %d/%d, want %d/%d", got[0].MaxSourceFactsTokens, got[0].MaxSourceFactsTokensPerObservation, total, perObs)
	}
	t.Run("PassesSourceFactsMaxTokensToRecall", func(t *testing.T) { limits(t, 999, -1) })
	t.Run("PassesSourceFactsPerObsTokensToRecall", func(t *testing.T) { limits(t, -1, 128) })
	t.Run("RecallWithPrecomputedQueryEmbeddingSkipsEmbedder", func(t *testing.T) {
		b := s.bank("test-precomputed-emb")
		vec, err := s.emb.Embed(context.Background(), []string{"test query"}, embeddings.Query)
		if err != nil {
			t.Fatal(err)
		}
		settings := pipeline.ConsolidationSettings{RecallBudget: "low", MaxTokens: 512, SourceFactsMaxTokens: -1, SourceFactsMaxTokensPerObservation: -1}
		before := s.embedQ
		if _, err := s.recall.Recall(context.Background(), pipeline.ConsolidationRequest(s.rc, b, "test query", []string{}, settings, vec[0])); err != nil {
			t.Fatal(err)
		}
		fatalIf(t, s.embedQ != before, "the precomputed vector was embedded again")
		if _, err := s.recall.Recall(context.Background(), pipeline.ConsolidationRequest(s.rc, b, "test query", []string{}, settings, nil)); err != nil {
			t.Fatal(err)
		}
		fatalIf(t, s.embedQ != before+1, "a recall without a vector should embed once, embedded %d", s.embedQ-before)
	})
}

// test_consolidation.py::test_count_observations_for_scope
func TestCountObservationsForScope(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-count-obs-scope")
	fatalIf(t, s.countScope(b, []string{"user:alice"}) != 0, "initially zero")
	for i, tl := range [][]string{{"user:alice"}, {"user:alice"}, {"user:bob"}, {"user:alice", "user:bob"}} {
		s.exec(`INSERT INTO `+s.table("memory_units")+` (id, bank_id, text, fact_type, tags, proof_count)
            VALUES (gen_random_uuid(), $1, $2, 'observation', $3, 1)`, b, "Observation "+string(rune('0'+i)), tl)
	}
	fatalIf(t, s.countScope(b, []string{"user:alice"}) != 3, "alice")
	fatalIf(t, s.countScope(b, []string{"user:bob"}) != 2, "bob")
	fatalIf(t, s.countScope(b, []string{"user:alice", "user:bob"}) != 1, "both")
}

// TestMaxObservationsPerScopeUpstream ports test_consolidation.py::test_max_observations_*.
func TestMaxObservationsPerScopeUpstream(t *testing.T) {
	s := newStack(t)
	t.Run("LimitsCreates", func(t *testing.T) {
		b := s.bank("test-max-obs-limit")
		s.setBankConfig(b, "max_observations_per_scope", int64(2))
		l := s.setLLM(onePerFact)
		defer s.setLLM(nil)
		for _, x := range []string{"Alice loves hiking.", "Bob swims daily.", "Charlie does yoga.", "Diana reads books.", "Eve plays violin."} {
			s.insert(b, x, []string{"scope:test"})
		}
		for range 5 {
			s.run(b, nil)
		}
		fatalIf(t, s.countScope(b, []string{"scope:test"}) != 2, "want exactly 2 observations, got %d", s.countScope(b, []string{"scope:test"}))
		fatalIf(t, l.scopeCalls("consolidation") < 1, "the LLM was not called")
	})
	t.Run("ZeroForbidsAllCreates", func(t *testing.T) {
		b := s.bank("test-max-obs-zero")
		s.setBankConfig(b, "max_observations_per_scope", int64(0))
		l := s.setLLM(onePerFact)
		defer s.setLLM(nil)
		for _, x := range []string{"Alice loves hiking.", "Bob swims daily.", "Charlie does yoga."} {
			s.insert(b, x, []string{"scope:test"})
		}
		for range 3 {
			s.run(b, nil)
		}
		fatalIf(t, s.countScope(b, []string{"scope:test"}) != 0, "limit 0 created observations")
		fatalIf(t, l.scopeCalls("consolidation") < 1, "the LLM was not called")
	})
	t.Run("AllowsUpdatesAtCapacity", func(t *testing.T) {
		b := s.bank("test-max-obs-updates")
		s.setBankConfig(b, "max_observations_per_scope", int64(1))
		var mu sync.Mutex
		calls := 0
		existing := ""
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return factAnswer(nil, nil, nil), nil
			}
			mu.Lock()
			defer mu.Unlock()
			calls++
			idList, _ := batchFacts(msgs)
			switch {
			case calls == 1 && len(idList) > 0:
				return factAnswer([]create{{text: "Alice hikes.", sources: idList[:1]}}, nil, nil), nil
			case calls >= 2 && len(idList) > 0 && existing != "":
				return factAnswer(nil, []update{{text: "Alice hikes and runs trails.", obsID: existing, sources: idList[:1]}}, nil), nil
			}
			return factAnswer(nil, nil, nil), nil
		})
		defer s.setLLM(nil)
		s.insert(b, "Alice loves hiking.", []string{"scope:test"})
		s.run(b, nil)
		obs := s.observations(b)
		fatalIf(t, len(obs) != 1, "should have created exactly 1 observation, got %d", len(obs))
		existing = obs[0].ID
		s.insert(b, "Alice runs on trails.", []string{"scope:test"})
		s.run(b, nil)
		fatalIf(t, s.countScope(b, []string{"scope:test"}) != 1, "update at capacity created an observation")
		fatalIf(t, !strings.Contains(strings.ToLower(s.observations(b)[0].Text), "trails"), "observation should have been updated")
	})
	t.Run("NoTagsSkipsLimit", func(t *testing.T) {
		b := s.bank("test-max-obs-no-tags")
		s.setBankConfig(b, "max_observations_per_scope", int64(1))
		s.setLLM(onePerFact)
		defer s.setLLM(nil)
		for _, x := range []string{"Alice hikes.", "Bob swims.", "Charlie does yoga."} {
			s.insert(b, x, []string{})
		}
		for range 3 {
			s.run(b, nil)
		}
		fatalIf(t, len(s.observations(b)) != 3, "want 3 observations, got %d", len(s.observations(b)))
	})
	t.Run("UnlimitedDefault", func(t *testing.T) {
		b := s.bank("test-max-obs-unlimited")
		s.setLLM(onePerFact)
		defer s.setLLM(nil)
		for _, x := range []string{"Alice hikes.", "Bob swims.", "Charlie yoga.", "Diana reads.", "Eve violin."} {
			s.insert(b, x, []string{"scope:test"})
		}
		for range 5 {
			s.run(b, nil)
		}
		fatalIf(t, s.countScope(b, []string{"scope:test"}) != 5, "want 5, got %d", s.countScope(b, []string{"scope:test"}))
	})
}

// TestTargetedConsolidationUpstream ports test_consolidation.py::test_targeted_consolidation_*.
func TestTargetedConsolidationUpstream(t *testing.T) {
	s := newStack(t)
	s.setLLM(onePerFact)
	t.Run("FiltersByScopes", func(t *testing.T) {
		b := s.bank("test-targeted")
		s.insert(b, "Alice likes hiking.", []string{"user:alice"})
		s.insert(b, "Bob likes swimming.", []string{"user:bob"})
		s.insert(b, "Charlie likes yoga.", []string{"user:charlie"})
		out := s.run(b, [][]string{{"user:alice"}})
		fatalIf(t, num(out, "memories_processed") != 1 || num(out, "observations_created") != 1, "result %v", out)
		fatalIf(t, s.countScope(b, []string{"user:alice"}) != 1, "alice observation")
		fatalIf(t, s.unconsolidated(b) != 2, "unconsolidated %d", s.unconsolidated(b))
		out = s.run(b, [][]string{{"user:bob"}})
		fatalIf(t, num(out, "memories_processed") != 1, "result %v", out)
		fatalIf(t, s.unconsolidated(b) != 1, "unconsolidated %d", s.unconsolidated(b))
	})
	t.Run("MultipleScopes", func(t *testing.T) {
		b := s.bank("test-targeted-multi")
		s.insert(b, "Alice likes hiking.", []string{"user:alice"})
		s.insert(b, "Bob likes swimming.", []string{"user:bob"})
		s.insert(b, "Charlie likes yoga.", []string{"user:charlie"})
		out := s.run(b, [][]string{{"user:alice"}, {"user:charlie"}})
		fatalIf(t, num(out, "memories_processed") != 2 || num(out, "observations_created") != 2, "result %v", out)
		fatalIf(t, s.unconsolidated(b) != 1, "unconsolidated %d", s.unconsolidated(b))
	})
	t.Run("NoScopesProcessesAll", func(t *testing.T) {
		b := s.bank("test-targeted-all")
		s.insert(b, "Alice likes hiking.", []string{"user:alice"})
		s.insert(b, "Bob likes swimming.", []string{"user:bob"})
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_processed") != 2 || num(out, "observations_created") != 2, "result %v", out)
	})
	t.Run("ContainsSemantics", func(t *testing.T) {
		b := s.bank("test-targeted-contains")
		s.insert(b, "Alice works on infra.", []string{"user:alice", "team:eng"})
		s.insert(b, "Bob likes swimming.", []string{"user:bob"})
		out := s.run(b, [][]string{{"user:alice"}})
		fatalIf(t, num(out, "memories_processed") != 1 || num(out, "observations_created") != 1, "result %v", out)
	})
}

// test_consolidation.py::test_enable_auto_consolidation_flag. Retain with auto-consolidation off
// queues no consolidation, so the facts stay pending and no observation appears.
func TestEnableAutoConsolidationFlag(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false")
	b := s.bank("test-auto-consol")
	s.retainSync(b, "Peter loves hiking in the mountains every weekend.")
	fatalIf(t, s.unconsolidated(b) == 0, "memories should remain unconsolidated")
	fatalIf(t, len(s.observations(b)) != 0, "no observations should be created")
	fatalIf(t, s.count(`SELECT count(*) FROM `+s.table("async_operations")+` WHERE bank_id = $1 AND operation_type = 'consolidation'`, b) != 0,
		"retain queued a consolidation")
}

// test_consolidation.py::test_create_observation_populates_search_vector_native
func TestCreateObservationPopulatesSearchVectorNative(t *testing.T) {
	s := newStack(t)
	if s.e.Config.Static.TextSearchExtension != "native" {
		t.Skip("only applies to the native text search backend")
	}
	b := s.bank("test-search-vector")
	s.retainSync(b, "Django uses middleware for request processing.")
	fatalIf(t, len(s.observations(b)) == 0, "consolidation should have created an observation")
	fatalIf(t, s.count(`SELECT count(*) FROM `+s.table("memory_units")+` WHERE bank_id = $1 AND fact_type = 'observation'
        AND search_vector IS NULL`, b) != 0, "search_vector must be populated")
}

// test_consolidation.py::test_consolidation_strategy_source_facts_limits_reach_the_scope_recall
func TestConsolidationStrategySourceFactsLimitsReachTheScopeRecall(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-strategy-sf")
	resolved, err := s.e.Resolver.Resolve(context.Background(), b, false)
	if err != nil {
		t.Fatal(err)
	}
	defTotal := resolved.Get("consolidation_source_facts_max_tokens")
	defPer := resolved.Get("consolidation_source_facts_max_tokens_per_observation")
	strategy := pyjson.NewOrderedMap()
	scope := pyjson.NewOrderedMap()
	scope.Set("tags", []any{"company:*"})
	strategy.Set("scopes", []any{scope})
	strategy.Set("consolidation_source_facts_max_tokens", int64(777))
	strategy.Set("consolidation_source_facts_max_tokens_per_observation", int64(77))
	s.setBankConfig(b, "consolidation_strategies", []any{strategy})
	var mu sync.Mutex
	limits := map[string][2]int{}
	s.onRecall = func(_ context.Context, r pipeline.Request) error {
		if reflect.DeepEqual(r.FactTypes, []string{"observation"}) && len(r.Tags) > 0 {
			mu.Lock()
			defer mu.Unlock()
			limits[strings.Join(r.Tags, ",")] = [2]int{r.MaxSourceFactsTokens, r.MaxSourceFactsTokensPerObservation}
		}
		return nil
	}
	defer func() { s.onRecall = nil }()
	s.retainItemsSync(b, nil, item("Dana met the Northwind founders; they are moving to open-weight models.",
		[]string{"user:dana", "company:acme"}, []any{[]any{"user:dana"}, []any{"company:acme"}}))
	fatalIf(t, limits["company:acme"] != [2]int{777, 77}, "company:acme limits %v", limits["company:acme"])
	want := [2]int{int(toInt(defTotal)), int(toInt(defPer))}
	fatalIf(t, limits["user:dana"] != want, "user:dana limits %v, want the bank-wide %v", limits["user:dana"], want)
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	}
	return -999
}

// test_consolidation.py::test_repeated_source_ids_are_stored_once
func TestRepeatedSourceIDsAreStoredOnce(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-dup-src")
	obsID := ""
	s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
		if scope != "consolidation" {
			return factAnswer(nil, nil, nil), nil
		}
		idList, _ := batchFacts(msgs)
		if len(idList) == 0 {
			return factAnswer(nil, nil, nil), nil
		}
		rep := slices.Repeat(idList[:1], 50)
		if obsID == "" {
			return factAnswer([]create{{text: "Alice hikes.", sources: rep}}, nil, nil), nil
		}
		return factAnswer(nil, []update{{text: "Alice hikes and runs trails.", obsID: obsID, sources: rep}}, nil), nil
	})
	first := s.insert(b, "Alice loves hiking.", nil)
	s.run(b, nil)
	obs := s.observations(b)
	fatalIf(t, len(obs) != 1 || !reflect.DeepEqual(obs[0].Sources, []string{first}) || obs[0].ProofCount != 1, "after create %+v", obs)
	obsID = obs[0].ID
	s.exec(`UPDATE `+s.table("memory_units")+` SET source_memory_ids = $1::uuid[], proof_count = 200 WHERE id = $2`,
		slices.Repeat([]string{first}, 200), obsID)
	second := s.insert(b, "Alice runs on trails.", nil)
	s.run(b, nil)
	obs = s.observations(b)
	fatalIf(t, len(obs) != 1 || !strings.Contains(obs[0].Text, "trails") || !reflect.DeepEqual(obs[0].Sources, []string{first, second}) ||
		obs[0].ProofCount != 2, "after update %+v", obs)
}
