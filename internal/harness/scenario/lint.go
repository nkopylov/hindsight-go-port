package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// HermesCalls are the call shapes tools/sdkcapture knows, with their marked fields.
var HermesCalls = map[string][]string{
	"retain-turn-append":  {"bank", "content", "document_id", "operation_id", "session_id", "timestamp"},
	"retain-turn-replace": {"bank", "content", "document_id", "message_count", "operation_id", "retained_at", "session_id", "timestamp", "turn_index"},
	"recall":              {"bank", "query"},
	"reflect":             {"bank", "query"},
	"operation-status":    {"bank", "operation_id"},
	"retry-operation":     {"bank", "operation_id"},
}

// Corpus rules (14 §9 exact mode); a step names the ones it is exempt from in lint_allow.
const (
	RuleMultiItem        = "multi_item"         // a retain call carries more than one document
	RuleNoEventDate      = "no_event_date"      // a retain item without a timestamp (absent, null, "" or "unset")
	RuleNoQueryTimestamp = "no_query_timestamp" // a recall without query_timestamp
	RuleNoTypes          = "no_types"           // a recall without types
	RuleDuplicateText    = "duplicate_text"     // a retained text already retained in the bank
)

var rules = []string{RuleMultiItem, RuleNoEventDate, RuleNoQueryTimestamp, RuleNoTypes, RuleDuplicateText}

// ExplicitEventDates reports whether every retain of the scenario names its event date. The lint makes a step
// that breaks this declare it, so the exemptions are the answer.
func (s *Scenario) ExplicitEventDates() bool {
	return !slices.ContainsFunc(s.Steps, func(st *Step) bool { return slices.Contains(st.LintAllow, RuleNoEventDate) })
}

// ScenarioFile is one loaded corpus file.
type ScenarioFile struct {
	Path     string
	Dir      string // first directory under the corpus root: synthetic, locomo, smoke
	Scenario *Scenario
}

// skipDirs are corpus subdirectories that hold no public scenarios.
var skipDirs = []string{"private", "sdk-bodies", "queries"}

// LoadCorpus loads every *.yaml scenario under root, sorted by path.
func LoadCorpus(root string) ([]*ScenarioFile, error) {
	var out []*ScenarioFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || slices.Contains(skipDirs, rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".yaml" {
			return nil
		}
		sc, err := Load(path)
		if err != nil {
			return err
		}
		dir, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		out = append(out, &ScenarioFile{Path: path, Dir: dir, Scenario: sc})
		return nil
	})
	return out, err
}

// FindScenario resolves a --scenario entry: a file path, or a scenario name (or its "S13" prefix)
// in the corpus.
func FindScenario(root, ref string) (string, error) {
	if _, err := os.Stat(ref); err == nil {
		return ref, nil
	}
	files, err := LoadCorpus(root)
	if err != nil {
		return "", err
	}
	var hits []string
	for _, f := range files {
		if f.Scenario.Name == ref || strings.HasPrefix(f.Scenario.Name, ref+"-") {
			hits = append(hits, f.Path)
		}
	}
	if len(hits) != 1 {
		return "", fmt.Errorf("scenario %q: %d matches in %s %v", ref, len(hits), root, hits)
	}
	return hits[0], nil
}

// Problem is one lint finding.
type Problem struct {
	Where string
	Msg   string
}

func (p Problem) String() string { return p.Where + ": " + p.Msg }

// LintReport is the outcome of Lint.
type LintReport struct {
	Problems  []Problem
	Scenarios int
	Steps     int
	Hermes    int            // hermes steps checked against their concrete capture
	Queries   map[string]int // per queries file
	Banks     map[string]string
	Dirs      map[string]int // scenarios per corpus directory
	Dir       string         // the directory Lint was pointed at, when it is one corpus directory
}

var (
	retainPathRe = regexp.MustCompile(`^/v1/default/banks/([^/]+)/memories$`)
	recallPathRe = regexp.MustCompile(`^/v1/default/banks/([^/]+)/memories/recall$`)
)

// Lint checks the corpus under root (plan P0.14): schema (Load), exact-mode rules, duplicate texts per
// bank, hermes steps equal to the concrete SDK capture, queries files, and the README coverage table.
func Lint(root string) (*LintReport, error) {
	rep := &LintReport{Queries: map[string]int{}, Banks: map[string]string{}, Dirs: map[string]int{}}
	if isCorpusDir(root) {
		root, rep.Dir = filepath.Dir(filepath.Clean(root)), filepath.Base(filepath.Clean(root))
	}
	files, err := LoadCorpus(root)
	if err != nil {
		return nil, err
	}
	templates, err := LoadTemplates(filepath.Join(root, "sdk-bodies"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	add := func(where, format string, a ...any) {
		rep.Problems = append(rep.Problems, Problem{where, fmt.Sprintf(format, a...)})
	}
	names := map[string]string{}
	var deviations string // docs/deviations.md, read on first use
	for _, f := range files {
		sc := f.Scenario
		rep.Scenarios++
		rep.Dirs[f.Dir]++
		for _, msg := range lintFamilies(sc) {
			add(f.Path, "%s", msg)
		}
		if prev, ok := names[sc.Name]; ok {
			add(f.Path, "scenario name %s also used by %s", sc.Name, prev)
		}
		names[sc.Name] = f.Path
		if sc.Corpus != f.Dir && !strings.HasPrefix(sc.Corpus, f.Dir+"/") {
			add(f.Path, "corpus %q, want the directory name %q or a fixture subtree of it", sc.Corpus, f.Dir)
		}
		if n := len(sc.Steps); n == 0 || sc.Steps[n-1].Kind != KindInvariants {
			add(f.Path, "the last step must be invariants (G0.11)")
		}
		var steps map[string]capturedStep
		texts := map[string]string{} // bank + text -> first step
		for _, st := range sc.Steps {
			rep.Steps++
			where := f.Path + " " + st.Name
			hit := map[string]bool{}
			for _, a := range st.LintAllow {
				if !slices.Contains(rules, a) {
					add(where, "lint_allow %q: unknown rule (rules: %s)", a, strings.Join(rules, ", "))
				}
			}
			violate := func(rule, format string, a ...any) {
				hit[rule] = true
				if !slices.Contains(st.LintAllow, rule) {
					add(where, rule+": "+format, a...)
				}
			}
			seen := func(bank, text string) {
				if other, ok := rep.Banks[bank]; ok && other != sc.Name {
					add(where, "bank %s is also used by scenario %s (queries name banks, so each belongs to one scenario)", bank, other)
				}
				rep.Banks[bank] = sc.Name
				k := bank + "\x00" + text
				if prev, ok := texts[k]; ok {
					violate(RuleDuplicateText, "text already retained in bank %s by step %s", bank, prev)
					return
				}
				texts[k] = st.Name
			}
			switch st.Kind {
			case KindHTTP:
				lintHTTP(st, violate, seen)
			case KindHermes:
				rep.Hermes++
				if steps == nil {
					steps, err = loadCapturedSteps(filepath.Join(root, "sdk-bodies", "steps", sc.Name+".json"))
					if err != nil {
						add(f.Path, "%v (run hsrun capture)", err)
						steps = map[string]capturedStep{}
					}
				}
				if msg := lintHermes(st, templates, steps[st.Name], seen); msg != "" {
					add(where, "%s", msg)
				}
			case KindInvariants:
				for name, id := range st.Invariants.ExpectViolations {
					if deviations == "" {
						b, err := os.ReadFile(filepath.Join(root, "..", "docs", "deviations.md"))
						if err != nil {
							add(where, "expect_violations: %v", err)
						}
						deviations = "\n" + string(b)
					}
					if !strings.Contains(deviations, "\n| "+id+" |") {
						add(where, "expect_violations %s: no row %s in docs/deviations.md", name, id)
					}
				}
			}
			for _, a := range st.LintAllow {
				if slices.Contains(rules, a) && !hit[a] {
					add(where, "lint_allow %q: the step does not break this rule", a)
				}
			}
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(MinScenarios)) {
		if n := rep.Dirs[dir]; n < MinScenarios[dir] {
			add(filepath.Join(root, dir), "%d scenarios, want >= %d", n, MinScenarios[dir])
		}
	}
	lintQueries(root, names, rep, add)
	lintCoverage(root, names, add)
	return rep, nil
}

type capturedStep struct {
	Method string  `json:"method"`
	Path   string  `json:"path"`
	Body   *string `json:"body"`
}

func loadCapturedSteps(path string) (map[string]capturedStep, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := map[string]capturedStep{}
	return m, json.Unmarshal(b, &m)
}

func lintHTTP(st *Step, violate func(rule, format string, a ...any), seen func(bank, text string)) {
	h := st.HTTP
	if h.Method != "POST" || h.Body == nil {
		return
	}
	raw, err := nodeJSON(h.Body, nil)
	if err != nil {
		return // Load validated it
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return
	}
	if m := retainPathRe.FindStringSubmatch(h.Path); m != nil {
		bank := m[1]
		items, _ := body["items"].([]any)
		docs := map[string]bool{}
		for _, it := range items {
			item, _ := it.(map[string]any)
			id, _ := item["document_id"].(string)
			docs[id] = true
			if ts, ok := item["timestamp"]; !ok || ts == nil || ts == "" || ts == "unset" {
				violate(RuleNoEventDate, "retain item without timestamp (event_date)")
			}
			c, _ := jcs.Marshal(item["content"])
			seen(bank, string(c))
		}
		if len(items) > 1 && (len(docs) > 1 || docs[""]) {
			violate(RuleMultiItem, "retain with %d items in %d documents (one document per call)", len(items), len(docs))
		}
	}
	if recallPathRe.MatchString(h.Path) {
		if _, ok := body["types"]; !ok {
			violate(RuleNoTypes, "recall without types")
		}
		if v, ok := body["query_timestamp"]; !ok || v == nil {
			violate(RuleNoQueryTimestamp, "recall without query_timestamp")
		}
	}
}

func lintHermes(st *Step, templates map[string]*Template, got capturedStep, seen func(bank, text string)) string {
	h := st.Hermes
	t := templates[h.Call]
	if t == nil {
		return fmt.Sprintf("hermes call %q: no template in sdk-bodies (run hsrun capture)", h.Call)
	}
	args, err := h.HermesArgs()
	if err != nil {
		return err.Error()
	}
	method, path, body, err := t.Request(args)
	if err != nil {
		return err.Error()
	}
	if strings.HasPrefix(h.Call, "retain-") {
		c, _ := jcs.Marshal(args["content"])
		seen(args["bank"], string(c))
	}
	if got.Method == "" {
		return "no concrete SDK capture of this step (run hsrun capture)"
	}
	if got.Method != method || got.Path != path {
		return fmt.Sprintf("filled template sends %s %s, the SDK sent %s %s", method, path, got.Method, got.Path)
	}
	if (got.Body == nil) != (body == nil) || got.Body != nil && !bytes.Equal([]byte(*got.Body), body) {
		g := ""
		if got.Body != nil {
			g = *got.Body
		}
		return fmt.Sprintf("filled template body differs from the SDK capture at byte %d:\n  template: %.300s\n  sdk:      %.300s",
			firstDiff(string(body), g), body, g)
	}
	return ""
}

func firstDiff(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// QueryFile is corpus/queries/<name>.yaml: recall queries against the final state of corpus scenarios.
type QueryFile struct {
	Description string   `yaml:"description"`
	MinQueries  int      `yaml:"min_queries"`
	Queries     []*Query `yaml:"queries"`
}

// Query is one recall request (POST /v1/default/banks/{bank}/memories/recall).
type Query struct {
	ID             string   `yaml:"id"`
	Lang           string   `yaml:"lang"`
	Scenario       string   `yaml:"scenario"`
	Bank           string   `yaml:"bank"`
	Query          string   `yaml:"query"`
	Types          []string `yaml:"types"`
	QueryTimestamp string   `yaml:"query_timestamp"`
	Note           string   `yaml:"note"`
	LintAllow      []string `yaml:"lint_allow"`
}

func lintQueries(root string, names map[string]string, rep *LintReport, add func(where, format string, a ...any)) {
	paths, _ := filepath.Glob(filepath.Join(root, "queries", "*.yaml"))
	ids := map[string]string{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			add(p, "%v", err)
			continue
		}
		var qf QueryFile
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&qf); err != nil {
			add(p, "%v", err)
			continue
		}
		rep.Queries[filepath.Base(p)] = len(qf.Queries)
		if len(qf.Queries) < qf.MinQueries {
			add(p, "%d queries, want >= %d", len(qf.Queries), qf.MinQueries)
		}
		for _, q := range qf.Queries {
			where := p + " " + q.ID
			if q.ID == "" || ids[q.ID] != "" {
				add(where, "missing or duplicate id")
			}
			ids[q.ID] = p
			if !slices.Contains([]string{"ru", "de", "en"}, q.Lang) {
				add(where, "lang %q: want ru, de or en", q.Lang)
			}
			if names[q.Scenario] == "" {
				add(where, "scenario %q is not in the corpus", q.Scenario)
			} else if rep.Banks[q.Bank] != q.Scenario {
				add(where, "bank %q is not retained into by scenario %s", q.Bank, q.Scenario)
			}
			if strings.TrimSpace(q.Query) == "" {
				add(where, "empty query")
			}
			if len(q.Types) == 0 && !slices.Contains(q.LintAllow, RuleNoTypes) {
				add(where, "no_types: query without types")
			}
			if q.QueryTimestamp == "" && !slices.Contains(q.LintAllow, RuleNoQueryTimestamp) {
				add(where, "no_query_timestamp: query without query_timestamp")
			}
		}
	}
}

var coverageRe = regexp.MustCompile(`\b[SR]\d+[a-z]?\b`)

// isCorpusDir reports whether dir is one directory of a corpus (corpus/retain) rather than its root:
// the root holds sdk-bodies.
func isCorpusDir(dir string) bool {
	_, own := os.Stat(filepath.Join(dir, "sdk-bodies"))
	_, parent := os.Stat(filepath.Join(dir, "..", "sdk-bodies"))
	return own != nil && parent == nil
}

// lintCoverage checks that every scenario named in the coverage table of corpus/README.md exists.
func lintCoverage(root string, names map[string]string, add func(where, format string, a ...any)) {
	p := filepath.Join(root, "README.md")
	b, err := os.ReadFile(p)
	if err != nil {
		add(p, "%v", err)
		return
	}
	_, table, ok := strings.Cut(string(b), "## Coverage")
	if !ok {
		add(p, "no \"## Coverage\" section")
		return
	}
	if i := strings.Index(table, "\n## "); i >= 0 {
		table = table[:i]
	}
	rows := 0
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") {
			continue
		}
		rows++
		for _, ref := range coverageRe.FindAllString(line, -1) {
			found := false
			for n := range names {
				if n == ref || strings.HasPrefix(n, ref+"-") {
					found = true
					break
				}
			}
			if !found {
				add(p, "coverage table names %s, which is not a corpus scenario", ref)
			}
		}
	}
	if rows < 2 {
		add(p, "coverage table is empty")
	}
}
