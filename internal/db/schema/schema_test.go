package schema

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestReadCatalogRetriesCacheLookup(t *testing.T) {
	xx := fmt.Errorf("index: %w", &pgconn.PgError{Code: "XX000", Message: "cache lookup failed for attribute 1 of relation 100071"})
	calls := 0
	fp, err := readCatalog(context.Background(), func() (string, error) {
		if calls++; calls < 3 {
			return "", xx
		}
		return "fp", nil
	})
	if err != nil || fp != "fp" || calls != 3 {
		t.Errorf("got %q, %v after %d calls, want fp after 3", fp, err, calls)
	}
	calls = 0
	if _, err := readCatalog(context.Background(), func() (string, error) { calls++; return "", xx }); !errors.Is(err, xx) || calls != catalogAttempts {
		t.Errorf("persistent XX000: err %v after %d calls", err, calls)
	}
	calls = 0
	other := &pgconn.PgError{Code: "42P01"}
	if _, err := readCatalog(context.Background(), func() (string, error) { calls++; return "", other }); !errors.Is(err, other) || calls != 1 {
		t.Errorf("other error: err %v after %d calls", err, calls)
	}
}

func TestLockID(t *testing.T) {
	if got := LockID("public"); got != 1466012922 {
		t.Errorf("LockID(public) = %d, want 1466012922", got)
	}
}

func TestOlderRevisions(t *testing.T) {
	if len(olderRevisions) != 121 || olderRevisions[headRevision] || !olderRevisions["5a366d414dce"] {
		t.Errorf("olderRevisions: %d entries, head %v, base %v", len(olderRevisions), olderRevisions[headRevision], olderRevisions["5a366d414dce"])
	}
}

func TestBankIndexName(t *testing.T) {
	if got := BankIndexName("worl", "e6fe8661-1516-4bbc-8000-000000000000"); got != "idx_mu_emb_worl_e6fe866115164bbc" {
		t.Errorf("got %s", got)
	}
}

// headFingerprint is a fingerprint of a schema at head built from the embedded expectation.
func headFingerprint(t *testing.T, e expected, optional []string, routines bool) string {
	t.Helper()
	lines := slices.Clone(e.required)
	lines = append(lines, optional...)
	if routines {
		lines = append(lines, e.routines...)
	}
	return strings.Join(lines, "\n") + "\n"
}

const embeddingLine = "column\tmemory_units\tembedding\tvector(N)\tnull\tdefault=\tgenerated= identity="

func TestDiffFingerprint(t *testing.T) {
	e, err := parseExpected(expectedText)
	if err != nil {
		t.Fatal(err)
	}
	var opts []string
	for l := range e.optional {
		opts = append(opts, l)
	}
	slices.Sort(opts)
	retyped := strings.Replace(headFingerprint(t, e, nil, true), "vector(N)", "vector(768)", 1)
	firstConstraint := slices.IndexFunc(e.required, func(l string) bool { return strings.HasPrefix(l, "constraint\t") })
	for _, c := range []struct {
		name  string
		fp    string
		diffs int
	}{
		{"all optional, routines", headFingerprint(t, e, opts, true), 0},
		{"no optional, no routines", headFingerprint(t, e, nil, false), 0},
		{"other dimension", retyped, 0},
		{"knowledge bank created by Hindsight", strings.NewReplacer(
			"kb_passages\tembedding\tvector\t", "kb_passages\tembedding\tvector(768)\t",
			"kb_passage_vectors\tembedding\tvector\t", "kb_passage_vectors\tembedding\tvector(768)\t",
		).Replace(headFingerprint(t, e, nil, false)) +
			"index\tidx_kbp_emb_d8249e4fbd47d9ab\tCREATE INDEX idx_kbp_emb_d8249e4fbd47d9ab ON kb_passages USING hnsw (embedding vector_cosine_ops) WHERE (bank_id = 'x'::text)\n" +
			"index\tidx_kbv_emb_d8249e4fbd47d9ab\tCREATE INDEX idx_kbv_emb_d8249e4fbd47d9ab ON kb_passage_vectors USING hnsw (((embedding)::halfvec(3072)) halfvec_cosine_ops) WHERE (bank_id = 'x'::text)\n", 0},
		{"one routine missing", headFingerprint(t, e, nil, false) + e.routines[0] + "\n", len(e.routines) - 1},
		{"extra index", headFingerprint(t, e, nil, false) + "index\tx\tCREATE INDEX x ON banks USING btree (name)\n", 1},
		{"missing constraint", strings.Replace(headFingerprint(t, e, nil, false), e.required[firstConstraint]+"\n", "", 1), 1},
		{"restored from pg_dump", strings.NewReplacer(
			"memory_units_bank_id_not_null\tNOT NULL", "memory_units_bank_id_not_null1\tNOT NULL",
			"ANY ((ARRAY['folder'::character varying, 'page'::character varying])::text[])", "ANY (ARRAY[('folder'::character varying)::text, ('page'::character varying)::text])",
		).Replace(headFingerprint(t, e, nil, true)), 0},
		{"re-embed running", strings.Replace(headFingerprint(t, e, nil, true), "constraint\t",
			"column\tmemory_units\tembedding_next\tvector(8)\tnull\tdefault=\tgenerated= identity=\nconstraint\t", 1) +
			"index\thindsight_reembed_todo_memory_units\tCREATE INDEX hindsight_reembed_todo_memory_units ON memory_units USING btree (id) WHERE ((embedding_next IS NULL) AND (embedding IS NOT NULL))\n" +
			"index\tidx_mental_models_embedding_hnsw\tCREATE INDEX idx_mental_models_embedding_hnsw ON mental_models USING hnsw (embedding_next vector_cosine_ops)\n" +
			"routine\thindsight_reembed_memory_units()\t0\nroutine\thindsight_reembed_mental_models()\t0\n", 0},
		{"re-embedded, the new column last", headFingerprint(t, e, nil, true), 0},
		{"rename-bank killed", strings.Replace(headFingerprint(t, e, nil, true),
			"REFERENCES banks(bank_id) ON DELETE CASCADE\n", "REFERENCES banks(bank_id) ON DELETE CASCADE DEFERRABLE\n", 1), 0},
		{"no embedding column", strings.Replace(headFingerprint(t, e, nil, true), embeddingLine+"\n", "", 1), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if strings.HasPrefix(c.name, "re-embedded") {
				i := strings.Index(c.fp, "column\tmental_models\t")
				c.fp = strings.Replace(c.fp[:i], embeddingLine+"\n", "", 1) + embeddingLine + "\n" + c.fp[i:]
			}
			if d := diffFingerprint(e, c.fp); len(d) != c.diffs {
				t.Errorf("%d diff lines, want %d: %v", len(d), c.diffs, d)
			}
		})
	}
	swapped := slices.Clone(e.required)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if d := diffFingerprint(e, strings.Join(swapped, "\n")); len(d) != 1 {
		t.Errorf("column order change: %v", d)
	}
}

func TestRevisionErrorTexts(t *testing.T) {
	for _, c := range []struct {
		versions []string
		older    bool
		pending  bool
		want     string
	}{
		{[]string{"b6d2f8a4c1e7"}, true, false, "older than hindsight-api 1.3.0 (kbtok1a2b3c4); run hindsight-api 1.3.0 once"},
		{[]string{"kbtok1a2b3c4"}, false, true, "below the head 987888d4c7fa"},
		{[]string{"ffff00001111"}, false, false, "does not know"},
		{[]string{"a", "b"}, false, false, "has 2 rows"},
	} {
		e := &RevisionError{Schema: "public", Versions: c.versions, Head: "987888d4c7fa", Pending: c.pending}
		if e.Older() != c.older || !strings.Contains(e.Error(), c.want) {
			t.Errorf("%v: older=%v %q", c.versions, e.Older(), e.Error())
		}
	}
}
