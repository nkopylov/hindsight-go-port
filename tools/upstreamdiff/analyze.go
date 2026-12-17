package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/specdiff"
)

const (
	proposalPort  = "port"
	proposalDefer = "defer"
	proposalSkip  = "skip"
)

var proposalRank = map[string]int{proposalSkip: 0, proposalDefer: 1, proposalPort: 2}

func stronger(a, b string) string {
	if proposalRank[b] > proposalRank[a] {
		return b
	}
	return a
}

// noteD9Schema marks a new revision of an out-of-scope area: Go must still carry its schema.
const noteD9Schema = "out of scope (D9), but the schema is required"

// Ref is a resolved ref.
type Ref struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// FileChange is one changed file of the range with its area and proposal.
type FileChange struct {
	Change
	Area     string   `json:"area"`
	Scope    string   `json:"scope"`
	Prod     bool     `json:"prod"`
	Go       []string `json:"go"`
	Unmapped string   `json:"unmapped,omitempty"`
	Proposal string   `json:"proposal"`
	Why      string   `json:"why"`
}

// Commit is one upstream commit of the range.
type Commit struct {
	SHA      string   `json:"sha"`
	Date     string   `json:"date"`
	Subject  string   `json:"subject"`
	Files    []string `json:"files"`
	Areas    []string `json:"areas"`
	Prod     bool     `json:"prod"`
	Flags    []string `json:"flags"`
	Proposal string   `json:"proposal"`
}

// Analysis is the classified diff of an upstream range.
type Analysis struct {
	From            Ref            `json:"from"`
	To              Ref            `json:"to"`
	PromptPin       string         `json:"prompt_pin"`
	Commits         []Commit       `json:"commits"`
	Files           []FileChange   `json:"files"`
	Unknown         []string       `json:"unknown"`
	NewRevisions    []Revision     `json:"new_revisions"`
	RemovedRevs     []Revision     `json:"removed_revisions"`
	EditedRevisions []string       `json:"edited_revision_files"`
	HeadsFrom       []string       `json:"heads_from"`
	HeadsTo         []string       `json:"heads_to"`
	Prompts         []PromptChange `json:"prompts_changed"`
	PromptDrift     []PromptChange `json:"prompts_drift"`
	PromptFuncs     []string       `json:"prompt_function_sources_touched"`
	PromptModules   []string       `json:"prompt_modules_changed"`
	Config          ConfigDiff     `json:"config"`
	OpenAPI         *SpecDiff      `json:"openapi"`
	Hermes          []FileChange   `json:"hermes"`
	ServerAdded     int            `json:"server_added"`
	ServerDeleted   int            `json:"server_deleted"`
}

// Options are the inputs of one analysis.
type Options struct {
	Repo, From, To string
	AreaMap        *AreaMap
	Prompts        *Prompts
	Routes         []specdiff.Route
}

func (o Options) paths() []string {
	return []string{o.AreaMap.ServerRoot, o.AreaMap.Extra["hermes"], o.AreaMap.Extra["openapi"]}
}

func classify(m *AreaMap, c Change) FileChange {
	fc := FileChange{Change: c, Go: []string{}}
	pl := m.Place(c.Path)
	switch {
	case !pl.Known:
		fc.Area, fc.Proposal, fc.Why = "?", proposalDefer, "file has no area: add it to area-map.yaml"
		return fc
	case pl.Area == "":
		fc.Area, fc.Unmapped, fc.Proposal, fc.Why = "unmapped", pl.Reason, proposalSkip, "unmapped: "+pl.Reason
		return fc
	}
	a := m.Areas[pl.Area]
	fc.Area, fc.Scope, fc.Prod = pl.Area, a.Scope, a.Prod
	fc.Go = append(fc.Go, a.Go...)
	switch {
	case isVersionFile(m, c.Path):
		fc.Proposal, fc.Why = proposalPort, "alembic revision: overlay SQL (P6.20)"
		if a.Scope == "d9" {
			fc.Why = noteD9Schema
		}
	case a.Scope == "d9":
		fc.Proposal, fc.Why = proposalSkip, "out of scope (D9)"
	case a.Scope == "python-only":
		fc.Proposal, fc.Why = proposalSkip, "Python runtime only"
	case a.Scope == "client":
		fc.Proposal, fc.Why = proposalDefer, "client: check the plugin's calls against the Go routes (D-R9)"
	case a.Prod:
		fc.Proposal, fc.Why = proposalPort, "prod path"
	default:
		fc.Proposal, fc.Why = proposalDefer, "in scope, not on the prod path"
	}
	return fc
}

// Analyze classifies the range from..to.
func Analyze(o Options) (*Analysis, error) {
	g := &Git{Dir: o.Repo}
	m := o.AreaMap
	from, err := g.Resolve(o.From)
	if err != nil {
		return nil, err
	}
	to, err := g.Resolve(o.To)
	if err != nil {
		return nil, err
	}
	a := &Analysis{From: Ref{o.From, from}, To: Ref{o.To, to}, PromptPin: o.Prompts.Pin}
	if err := o.Prompts.Bind(g); err != nil {
		return nil, err
	}

	changes, err := g.DiffFiles(from, to, o.paths())
	if err != nil {
		return nil, err
	}
	touched := map[string]bool{}
	for _, c := range changes {
		touched[c.Path] = true
		fc := classify(m, c)
		if fc.Area == "?" {
			a.Unknown = append(a.Unknown, c.Path)
		}
		if _, ok := m.Rel(c.Path); ok {
			a.ServerAdded += c.Added
			a.ServerDeleted += c.Deleted
		}
		if fc.Area == "hermes-plugin" {
			a.Hermes = append(a.Hermes, fc)
			continue
		}
		a.Files = append(a.Files, fc)
		if isVersionFile(m, c.Path) && c.Status == "M" {
			a.EditedRevisions = append(a.EditedRevisions, c.Path)
		}
	}

	// alembic
	revFrom, err := revisionsAt(g, m, from)
	if err != nil {
		return nil, err
	}
	revTo, err := revisionsAt(g, m, to)
	if err != nil {
		return nil, err
	}
	a.HeadsFrom, a.HeadsTo = heads(revFrom), heads(revTo)
	var added []Revision
	for id, r := range revTo {
		if _, ok := revFrom[id]; !ok {
			added = append(added, r)
		}
	}
	for _, r := range topo(added) {
		fc := classify(m, Change{Path: r.File})
		r.Area, r.Scope = fc.Area, fc.Scope
		if fc.Scope == "d9" {
			r.Note = noteD9Schema
		}
		a.NewRevisions = append(a.NewRevisions, r)
	}
	for id, r := range revFrom {
		if _, ok := revTo[id]; !ok {
			a.RemovedRevs = append(a.RemovedRevs, r)
		}
	}
	slices.SortFunc(a.RemovedRevs, func(x, y Revision) int { return strings.Compare(x.ID, y.ID) })

	// prompts
	if a.Prompts, a.PromptDrift, err = o.Prompts.Changed(g, from, to, touched); err != nil {
		return nil, err
	}
	for _, s := range o.Prompts.FunctionSourced(touched) {
		a.PromptFuncs = append(a.PromptFuncs, s.ID)
	}
	for p := range o.Prompts.Modules {
		if touched[p] {
			a.PromptModules = append(a.PromptModules, p)
		}
	}
	slices.Sort(a.PromptModules)

	// config.py
	cfgFile := m.ServerRoot + "/config.py"
	if touched[cfgFile] {
		ca, err := configAt(g, from, cfgFile)
		if err != nil {
			return nil, err
		}
		cb, err := configAt(g, to, cfgFile)
		if err != nil {
			return nil, err
		}
		a.Config = diffConfig(ca, cb)
	}

	// openapi.json
	specFile := m.Extra["openapi"]
	if touched[specFile] {
		sa, _, err := g.Show(from, specFile)
		if err != nil {
			return nil, err
		}
		sb, _, err := g.Show(to, specFile)
		if err != nil {
			return nil, err
		}
		if a.OpenAPI, err = diffSpecs(sa, sb, o.Routes); err != nil {
			return nil, err
		}
		for i := range a.Files {
			if a.Files[i].Path == specFile {
				a.Files[i].Proposal = a.OpenAPI.Proposal
				a.Files[i].Why = "by openapi.json operations and docs/routes.tsv"
			}
		}
	}

	// commits
	byPath := map[string]FileChange{}
	for _, f := range a.Files {
		byPath[f.Path] = f
	}
	for _, f := range a.Hermes {
		byPath[f.Path] = f
	}
	log, err := g.Log(from, to, o.paths())
	if err != nil {
		return nil, err
	}
	for _, e := range log {
		c, err := commitOf(g, m, o.Prompts, e, byPath)
		if err != nil {
			return nil, err
		}
		a.Commits = append(a.Commits, c)
	}
	a.nonNil()
	return a, nil
}

// nonNil makes empty lists encode as [] rather than null.
func (a *Analysis) nonNil() {
	for _, s := range []*[]string{&a.Unknown, &a.EditedRevisions, &a.HeadsFrom, &a.HeadsTo, &a.PromptFuncs,
		&a.PromptModules} {
		if *s == nil {
			*s = []string{}
		}
	}
	for _, s := range []*[]Revision{&a.NewRevisions, &a.RemovedRevs} {
		if *s == nil {
			*s = []Revision{}
		}
	}
	for _, s := range []*[]PromptChange{&a.Prompts, &a.PromptDrift} {
		if *s == nil {
			*s = []PromptChange{}
		}
	}
	for _, s := range []*[]FileChange{&a.Files, &a.Hermes} {
		if *s == nil {
			*s = []FileChange{}
		}
	}
	if a.Commits == nil {
		a.Commits = []Commit{}
	}
}

func commitOf(g *Git, m *AreaMap, p *Prompts, e LogEntry, byPath map[string]FileChange) (Commit, error) {
	c := Commit{SHA: e.SHA, Date: e.Date, Subject: e.Subject, Files: []string{}, Areas: []string{}, Flags: []string{},
		Proposal: proposalSkip}
	areas := map[string]bool{}
	touched := map[string]bool{}
	var flags []string
	addFlag := func(f string) {
		if !slices.Contains(flags, f) {
			flags = append(flags, f)
		}
	}
	for _, ch := range e.Files {
		touched[ch.Path] = true
		c.Files = append(c.Files, ch.Path)
		fc, ok := byPath[ch.Path]
		if !ok { // changed in this commit, but equal at both ends of the range
			fc = classify(m, ch)
		}
		areas[fc.Area] = true
		c.Prod = c.Prod || fc.Prod
		if !ok && fc.Proposal == proposalPort {
			fc.Proposal = proposalDefer // net effect over the range is nil
		}
		c.Proposal = stronger(c.Proposal, fc.Proposal)
		switch {
		case isVersionFile(m, ch.Path):
			addFlag("migration")
		case fc.Area == "openapi":
			addFlag("openapi")
		case fc.Area == "hermes-plugin":
			addFlag("hermes")
		}
		if fc.Scope == "d9" {
			addFlag("d9")
		}
	}
	changed, _, err := p.Changed(g, e.Parent, e.SHA, touched)
	if err != nil {
		return c, err
	}
	for _, pc := range changed {
		addFlag("prompt:" + pc.ID)
	}
	for f := range touched {
		if p.Modules[f] {
			addFlag("prompt-module")
			break
		}
	}
	cfgFile := m.ServerRoot + "/config.py"
	if touched[cfgFile] {
		ca, err := configAt(g, e.Parent, cfgFile)
		if err != nil {
			return c, err
		}
		cb, err := configAt(g, e.SHA, cfgFile)
		if err != nil {
			return c, err
		}
		if d := diffConfig(ca, cb); !d.Empty() {
			addFlag("config:" + capped(d.Names(), 3))
		}
	}
	for ar := range areas {
		c.Areas = append(c.Areas, ar)
	}
	slices.Sort(c.Areas)
	if len(c.Files) == 0 {
		addFlag("merge")
	}
	c.Flags = append(c.Flags, flags...)
	return c, nil
}

func capped(xs []string, n int) string {
	if len(xs) <= n {
		return strings.Join(xs, ",")
	}
	return strings.Join(xs[:n], ",") + fmt.Sprintf(",…(+%d)", len(xs)-n)
}
