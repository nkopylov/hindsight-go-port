package schema

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema/catalog"
)

// ExpectedFile is the catalog fingerprint of a schema at the head of the embedded chain and
// BaseFile that of one at the bootstrap revision; tools/schemasnap writes both.
const (
	ExpectedFile = "expected.fingerprint"
	BaseFile     = "base.fingerprint"
)

var (
	//go:embed expected.fingerprint
	expectedText string
	//go:embed base.fingerprint
	baseText string
)

const (
	sectionRevision = "# revision "
	sectionRequired = "# required"
	sectionOptional = "# optional"
	sectionRoutines = "# routines"
)

var (
	vectorTypmodRe = regexp.MustCompile(`\bvector\(\d+\)`)
	// What Hindsight changes at run time once a knowledge bank exists: the size of the passage
	// vectors, and two vector indexes per knowledge bank (AlloyDB ScaNN: one per table).
	kbVectorRe    = regexp.MustCompile(`^(column\tkb_passage(?:s|_vectors)\tembedding\tvector)\(N\)`)
	kbBankIndexRe = regexp.MustCompile(`^index\tidx_kb(?:[pv]_emb_[0-9a-f]{16}|_passages_embedding|_passage_vectors_embedding)\t`)
	// What `hindsight-admin reembed` adds until --finish: the column being filled, indexes on it, the
	// index of the rows still to do and the trigger functions.
	reembedRe = regexp.MustCompile(`^(column\t(memory_units|mental_models)\tembedding_next\t|index\thindsight_reembed_todo_|index\t[^\t]+\t.*\(embedding_next |routine\thindsight_reembed_(memory_units|mental_models)\(\)\t)`)
	// The swap of a re-embed leaves the new embedding column at the end of its table, repair-knowledge-bank the
	// new search_vector.
	movedColumnRe = regexp.MustCompile(`^column\t(?:(memory_units|mental_models)\tembedding|kb_passages\tsearch_vector)\t`)
	// rename-bank makes the bank_id keys deferrable while it runs; one that was killed leaves them so.
	deferrableRe = regexp.MustCompile(`^(constraint\t.*\tFOREIGN KEY .*) DEFERRABLE$`)
	// Lines a schema at head may lack: the FK only the first migrated schema gets (DV-03), the
	// mental_models vector index under either of its names, and the three text-search indexes;
	// the reconcile steps rebuild the missing indexes.
	optionalRe = regexp.MustCompile(`^(constraint\tinvalidated_memory_units\tinvalidated_mu_document_fkey|index\tidx_mental_models_embedding(_hnsw)?|index\tidx_(memory_units|mental_models|session_turns)_text_search)\t`)
)

// A schema restored from pg_dump differs from the migrated one in two harmless ways: varchar
// IN-list CHECKs re-parse with per-element casts, and NOT NULL names an earlier table took get a
// numeric suffix. Both are folded back to the migrated form.
var (
	restoredInListRe = regexp.MustCompile(`ANY \(ARRAY\[((?:\('[^']*'::character varying\)::text(?:, )?)+)\]\)`)
	restoredElemRe   = regexp.MustCompile(`\(('[^']*'::character varying)\)::text`)
	restoredNotNull  = regexp.MustCompile(`^(constraint\t[^\t]+\t[^\t]+_not_null)\d+(\tNOT NULL )`)
)

// FoldRestored applies the restore folding to every line of a fingerprint text.
func FoldRestored(fp string) string {
	lines := strings.Split(fp, "\n")
	for i, l := range lines {
		lines[i] = foldRestored(l)
	}
	return strings.Join(lines, "\n")
}

func foldRestored(line string) string {
	line = restoredNotNull.ReplaceAllString(line, "$1$2")
	return restoredInListRe.ReplaceAllStringFunc(line, func(m string) string {
		inner := restoredInListRe.FindStringSubmatch(m)[1]
		return "ANY ((ARRAY[" + restoredElemRe.ReplaceAllString(inner, "$1") + "])::text[])"
	})
}

// expected is a parsed expected fingerprint.
type expected struct {
	revision string
	required []string
	optional map[string]bool
	routines []string
}

// split normalises the vector typmods of a fingerprint and sorts its lines into the three groups.
func split(fp string) (required, optional, routines []string) {
	for _, line := range strings.Split(strings.TrimRight(fp, "\n"), "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "sha256\t") || kbBankIndexRe.MatchString(line), reembedRe.MatchString(line):
		case strings.HasPrefix(line, "routine\t"):
			routines = append(routines, line)
		default:
			line = foldRestored(vectorTypmodRe.ReplaceAllString(line, "vector(N)"))
			line = kbVectorRe.ReplaceAllString(line, "$1")
			line = deferrableRe.ReplaceAllString(line, "$1")
			if optionalRe.MatchString(line) {
				optional = append(optional, line)
			} else {
				required = append(required, line)
			}
		}
	}
	return required, optional, routines
}

// ExpectedFingerprint builds the expected-fingerprint file of revision from the fingerprints of
// reference schemas (catalog.Fingerprint text, keyed by a label for errors): they must agree on
// every required line, and the routines of those that have any must agree.
func ExpectedFingerprint(revision string, fps map[string]string) (string, error) {
	labels := make([]string, 0, len(fps))
	for l := range fps {
		labels = append(labels, l)
	}
	slices.Sort(labels)
	var req, routines []string
	opt := map[string]bool{}
	for i, l := range labels {
		r, o, rt := split(fps[l])
		if i == 0 {
			req = r
		} else if !slices.Equal(r, req) {
			return "", fmt.Errorf("%s and %s differ in required catalog lines", labels[0], l)
		}
		for _, line := range o {
			opt[line] = true
		}
		if len(rt) > 0 {
			if routines != nil && !slices.Equal(rt, routines) {
				return "", fmt.Errorf("%s has different routines", l)
			}
			routines = rt
		}
	}
	if len(routines) == 0 {
		return "", fmt.Errorf("no reference schema has the routines")
	}
	optional := make([]string, 0, len(opt))
	for line := range opt {
		optional = append(optional, line)
	}
	slices.Sort(optional)
	var b strings.Builder
	b.WriteString(sectionRevision + revision + "\n")
	for _, sec := range []struct {
		name  string
		lines []string
	}{{sectionRequired, req}, {sectionOptional, optional}, {sectionRoutines, routines}} {
		b.WriteString(sec.name + "\n")
		for _, line := range sec.lines {
			b.WriteString(line + "\n")
		}
	}
	return b.String(), nil
}

func parseExpected(text string) (expected, error) {
	e := expected{optional: map[string]bool{}}
	var sec string
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if rev, ok := strings.CutPrefix(line, sectionRevision); ok {
			e.revision = rev
			continue
		}
		if strings.HasPrefix(line, "# ") {
			sec = line
			continue
		}
		switch sec {
		case sectionRequired:
			e.required = append(e.required, line)
		case sectionOptional:
			e.optional[line] = true
		case sectionRoutines:
			e.routines = append(e.routines, line)
		default:
			return e, fmt.Errorf("schema: %s: line outside a section", ExpectedFile)
		}
	}
	if e.revision == "" || len(e.required) == 0 || len(e.routines) == 0 {
		return e, fmt.Errorf("schema: %s is incomplete", ExpectedFile)
	}
	return e, nil
}

// expectedAt is the expected fingerprint of a schema at head: the chain head's, else the
// bootstrap revision's (a chain whose files leave the catalog as it is, in tests and rehearsals).
func expectedAt(head string) (expected, error) {
	e, err := parseExpected(expectedText)
	if err != nil || e.revision == head {
		return e, err
	}
	return parseExpected(baseText)
}

// VerifyError is a schema at a revision whose catalog is not the expected one.
type VerifyError struct {
	Schema   string
	Revision string
	Diff     []string // "-expected" / "+actual" lines
}

func (e *VerifyError) Error() string {
	const show = 6
	d := e.Diff
	more := ""
	if len(d) > show {
		more = fmt.Sprintf(" (and %d more)", len(d)-show)
		d = d[:show]
	}
	return fmt.Sprintf("schema %q is at revision %s but its catalog differs from the expected one in %d line(s)%s:\n%s",
		e.Schema, e.Revision, len(e.Diff), more, strings.Join(d, "\n"))
}

// diffFingerprint compares a schema's fingerprint with the expected one: apart from optional
// lines it must have exactly the required lines in their order, and the routines must be all of
// the expected ones or none.
func diffFingerprint(e expected, fp string) []string {
	got, opt, routines := split(fp)
	var diff []string
	for _, line := range opt {
		if !e.optional[line] {
			got = append(got, line)
		}
	}
	if !slices.Equal(movedLast(got), movedLast(e.required)) {
		diff = sortedDiff(e.required, got)
		if len(diff) == 0 {
			diff = []string{"+(same catalog lines in a different order, e.g. column positions)"}
		}
	}
	if len(routines) > 0 && !slices.Equal(routines, e.routines) {
		diff = append(diff, sortedDiff(e.routines, routines)...)
	}
	return diff
}

// movedLast is lines with the columns that may move after all others: their position is free.
func movedLast(lines []string) []string {
	var rest, moved []string
	for _, l := range lines {
		if movedColumnRe.MatchString(l) {
			moved = append(moved, l)
		} else {
			rest = append(rest, l)
		}
	}
	return append(rest, moved...)
}

func sortedDiff(want, got []string) []string {
	want, got = slices.Clone(want), slices.Clone(got)
	slices.Sort(want)
	slices.Sort(got)
	var diff []string
	req := got
	i, j := 0, 0
	for i < len(want) || j < len(req) {
		switch {
		case j == len(req) || (i < len(want) && want[i] < req[j]):
			diff = append(diff, "-"+want[i])
			i++
		case i == len(want) || req[j] < want[i]:
			diff = append(diff, "+"+req[j])
			j++
		default:
			i++
			j++
		}
	}
	return diff
}

const (
	catalogAttempts   = 5
	catalogRetryDelay = 100 * time.Millisecond
)

// readCatalog retries XX000: the reference reconciles the embedding indexes after releasing the
// migration lock, and pg_get_indexdef fails on an index dropped while the read runs.
func readCatalog(ctx context.Context, read func() (string, error)) (string, error) {
	for i := 1; ; i++ {
		fp, err := read()
		var pgErr *pgconn.PgError
		if err == nil || i == catalogAttempts || !errors.As(err, &pgErr) || pgErr.Code != "XX000" {
			return fp, err
		}
		slog.Debug(fmt.Sprintf("Catalog changed while reading it, retrying: %v", err))
		if err := sleep(ctx, catalogRetryDelay); err != nil {
			return "", err
		}
	}
}

func verify(ctx context.Context, conn *pgx.Conn, schema, head string) error {
	e, err := expectedAt(head)
	if err != nil {
		return err
	}
	fp, err := readCatalog(ctx, func() (string, error) {
		fp, _, err := catalog.Fingerprint(ctx, conn, schema)
		return fp, err
	})
	if err != nil {
		return err
	}
	if diff := diffFingerprint(e, fp); len(diff) > 0 {
		return &VerifyError{Schema: schema, Revision: head, Diff: diff}
	}
	return nil
}
