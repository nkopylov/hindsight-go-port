package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------- alembic revisions

// Revision is one alembic revision file.
type Revision struct {
	ID    string   `json:"id"`
	Down  []string `json:"down"`
	File  string   `json:"file"`
	Area  string   `json:"area,omitempty"`
	Scope string   `json:"scope,omitempty"`
	Note  string   `json:"note,omitempty"`
}

var (
	revRE  = regexp.MustCompile(`(?m)^revision(?:\s*:\s*str)?\s*=\s*["']([^"']+)["']`)
	downRE = regexp.MustCompile(`(?m)^down_revision[^=]*=\s*(.+)$`)
	strRE  = regexp.MustCompile(`["']([^"']+)["']`)
)

func parseRevision(file string, src []byte) (Revision, bool) {
	m := revRE.FindSubmatch(src)
	if m == nil {
		return Revision{}, false
	}
	r := Revision{ID: string(m[1]), File: file, Down: []string{}}
	if d := downRE.FindSubmatch(src); d != nil {
		for _, s := range strRE.FindAllSubmatch(d[1], -1) {
			r.Down = append(r.Down, string(s[1]))
		}
	}
	return r, true
}

func versionsDir(m *AreaMap) string { return m.ServerRoot + "/alembic/versions" }

func isVersionFile(m *AreaMap, p string) bool {
	return path.Dir(p) == versionsDir(m) && strings.HasSuffix(p, ".py")
}

// revisionsAt reads every revision at a commit.
func revisionsAt(g *Git, m *AreaMap, commit string) (map[string]Revision, error) {
	files, err := g.ListTree(commit, versionsDir(m))
	if err != nil {
		return nil, err
	}
	revs := map[string]Revision{}
	for _, f := range files {
		if !isVersionFile(m, f) {
			continue
		}
		src, _, err := g.Show(commit, f)
		if err != nil {
			return nil, err
		}
		if r, ok := parseRevision(f, src); ok {
			revs[r.ID] = r
		}
	}
	return revs, nil
}

// heads are the revisions no other revision names as its down revision.
func heads(revs map[string]Revision) []string {
	child := map[string]bool{}
	for _, r := range revs {
		for _, d := range r.Down {
			child[d] = true
		}
	}
	var hs []string
	for id := range revs {
		if !child[id] {
			hs = append(hs, id)
		}
	}
	slices.Sort(hs)
	return hs
}

// topo orders the given revisions parents first, ties by id.
func topo(sel []Revision) []Revision {
	in := map[string]bool{}
	for _, r := range sel {
		in[r.ID] = true
	}
	done := map[string]bool{}
	var out []Revision
	for len(out) < len(sel) {
		var ready []Revision
		for _, r := range sel {
			if done[r.ID] {
				continue
			}
			ok := true
			for _, d := range r.Down {
				if in[d] && !done[d] {
					ok = false
				}
			}
			if ok {
				ready = append(ready, r)
			}
		}
		if len(ready) == 0 { // cycle: keep the rest by id
			for _, r := range sel {
				if !done[r.ID] {
					ready = append(ready, r)
				}
			}
		}
		slices.SortFunc(ready, func(a, b Revision) int { return strings.Compare(a.ID, b.ID) })
		for _, r := range ready {
			done[r.ID] = true
			out = append(out, r)
		}
	}
	return out
}

// ---------------------------------------------------------------- prompts

type promptLock struct {
	Package struct {
		Version string `json:"version"`
	} `json:"package"`
	Files map[string]struct {
		ID     string `json:"id"`
		Source string `json:"source"`
	} `json:"files"`
}

type promptManifest struct {
	CheckModules []string `yaml:"check_modules"`
}

// PromptSource is one locked prompt and the upstream lines it was extracted from.
type PromptSource struct {
	ID    string
	File  string // repository path
	First int    // 0 when the source names a function
	Last  int
}

// Prompts holds the phase-0 lock: the pinned ref and each prompt's source block.
type Prompts struct {
	Pin     string
	Sources []PromptSource
	Modules map[string]bool // check_modules and files with function-sourced prompts, repository paths
	blocks  map[string][]byte
}

var lineRange = regexp.MustCompile(`^(.+):(\d+)-(\d+)$`)

// LoadPrompts reads the lock and the manifest's check_modules.
func LoadPrompts(lockPath, manifestPath string, m *AreaMap) (*Prompts, error) {
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, err
	}
	var lock promptLock
	if err := json.Unmarshal(b, &lock); err != nil {
		return nil, fmt.Errorf("%s: %w", lockPath, err)
	}
	mb, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var man promptManifest
	if err := yaml.Unmarshal(mb, &man); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	if lock.Package.Version == "" {
		return nil, fmt.Errorf("%s: no package.version", lockPath)
	}
	p := &Prompts{Pin: "v" + lock.Package.Version, Modules: map[string]bool{}}
	for _, mod := range man.CheckModules {
		p.Modules[m.ServerRoot+"/"+mod] = true
	}
	for _, f := range lock.Files {
		s := PromptSource{ID: f.ID}
		if mm := lineRange.FindStringSubmatch(f.Source); mm != nil {
			s.File = m.ServerRoot + "/" + mm[1]
			s.First, _ = strconv.Atoi(mm[2])
			s.Last, _ = strconv.Atoi(mm[3])
		} else {
			file, _, _ := strings.Cut(f.Source, ":")
			s.File = m.ServerRoot + "/" + file
		}
		p.Sources = append(p.Sources, s)
		if s.First == 0 {
			p.Modules[s.File] = true
		}
	}
	slices.SortFunc(p.Sources, func(a, b PromptSource) int { return strings.Compare(a.ID, b.ID) })
	return p, nil
}

// Bind reads each line-ranged source block at the pinned ref.
func (p *Prompts) Bind(g *Git) error {
	pin, err := g.Resolve(p.Pin)
	if err != nil {
		return fmt.Errorf("prompt lock pin: %w", err)
	}
	p.blocks = map[string][]byte{}
	for _, s := range p.Sources {
		if s.First == 0 {
			continue
		}
		src, ok, err := g.Show(pin, s.File)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("prompt %s: %s missing at %s", s.ID, s.File, p.Pin)
		}
		lines := bytes.SplitAfter(src, []byte("\n"))
		if s.Last > len(lines) || s.First > s.Last {
			return fmt.Errorf("prompt %s: lines %d-%d outside %s at %s", s.ID, s.First, s.Last, s.File, p.Pin)
		}
		p.blocks[s.ID] = bytes.Join(lines[s.First-1:s.Last], nil)
	}
	return nil
}

// present reports whether the pinned text of a prompt is in its file at a commit.
func (p *Prompts) present(g *Git, commit string, s PromptSource) (bool, error) {
	if commit == "" {
		return false, nil
	}
	src, ok, err := g.Show(commit, s.File)
	if err != nil || !ok {
		return false, err
	}
	return bytes.Contains(src, p.blocks[s.ID]), nil
}

// PromptChange is a locked prompt whose pinned text differs between two commits.
type PromptChange struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	AtFrom bool   `json:"pinned_text_at_from"`
	AtTo   bool   `json:"pinned_text_at_to"`
}

// Changed lists the line-ranged prompts whose pinned text is at one commit and not at the other, and those
// absent at both (drift).
func (p *Prompts) Changed(g *Git, from, to string, touched map[string]bool) (changed, drift []PromptChange, err error) {
	for _, s := range p.Sources {
		if s.First == 0 || !touched[s.File] {
			continue
		}
		a, err := p.present(g, from, s)
		if err != nil {
			return nil, nil, err
		}
		b, err := p.present(g, to, s)
		if err != nil {
			return nil, nil, err
		}
		c := PromptChange{ID: s.ID, File: s.File, AtFrom: a, AtTo: b}
		switch {
		case a != b:
			changed = append(changed, c)
		case !a:
			drift = append(drift, c)
		}
	}
	return changed, drift, nil
}

// FunctionSourced lists the prompts extracted from a function in a touched file.
func (p *Prompts) FunctionSourced(touched map[string]bool) []PromptSource {
	var out []PromptSource
	for _, s := range p.Sources {
		if s.First == 0 && touched[s.File] {
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------- config.py keys

// ConfigKeys are the env names and defaults of config.py.
type ConfigKeys struct {
	Env      map[string]string // ENV_X → HINDSIGHT_API_...
	Defaults map[string]string // DEFAULT_X → first line of the value
}

var (
	envRE     = regexp.MustCompile(`(?m)^(ENV_[A-Z0-9_]+)\s*(?::[^=]+)?=\s*["']([^"']+)["']`)
	defaultRE = regexp.MustCompile(`(?m)^(DEFAULT_[A-Z0-9_]+)\s*(?::[^=]+)?=\s*(.*)$`)
)

func parseConfig(src []byte) ConfigKeys {
	k := ConfigKeys{Env: map[string]string{}, Defaults: map[string]string{}}
	for _, m := range envRE.FindAllSubmatch(src, -1) {
		k.Env[string(m[1])] = string(m[2])
	}
	for _, m := range defaultRE.FindAllSubmatch(src, -1) {
		v := string(m[2])
		if i := strings.Index(v, "  #"); i >= 0 {
			v = v[:i]
		}
		k.Defaults[string(m[1])] = strings.TrimSpace(v)
	}
	return k
}

// ConfigDiff is the key-level change of config.py.
type ConfigDiff struct {
	AddedEnv       []string        `json:"added_env"`
	RemovedEnv     []string        `json:"removed_env"`
	RenamedEnv     []string        `json:"renamed_env"`
	ChangedDefault []DefaultChange `json:"changed_defaults"`
	AddedDefault   []string        `json:"added_defaults"`
	RemovedDefault []string        `json:"removed_defaults"`
}

// DefaultChange is a DEFAULT_ constant whose value changed.
type DefaultChange struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

// Empty reports no key-level change.
func (d ConfigDiff) Empty() bool {
	return len(d.AddedEnv)+len(d.RemovedEnv)+len(d.RenamedEnv)+len(d.ChangedDefault)+len(d.AddedDefault)+
		len(d.RemovedDefault) == 0
}

// Names lists the changed names, for a commit's flag.
func (d ConfigDiff) Names() []string {
	var n []string
	n = append(n, d.AddedEnv...)
	n = append(n, d.RemovedEnv...)
	n = append(n, d.RenamedEnv...)
	for _, c := range d.ChangedDefault {
		n = append(n, c.Name)
	}
	n = append(n, d.AddedDefault...)
	n = append(n, d.RemovedDefault...)
	return n
}

func diffConfig(a, b ConfigKeys) ConfigDiff {
	d := ConfigDiff{}
	for k, v := range b.Env {
		switch old, ok := a.Env[k]; {
		case !ok:
			d.AddedEnv = append(d.AddedEnv, v)
		case old != v:
			d.RenamedEnv = append(d.RenamedEnv, old+" → "+v)
		}
	}
	for k, v := range a.Env {
		if _, ok := b.Env[k]; !ok {
			d.RemovedEnv = append(d.RemovedEnv, v)
		}
	}
	for k, v := range b.Defaults {
		switch old, ok := a.Defaults[k]; {
		case !ok:
			d.AddedDefault = append(d.AddedDefault, k)
		case old != v:
			d.ChangedDefault = append(d.ChangedDefault, DefaultChange{Name: k, From: old, To: v})
		}
	}
	for k := range a.Defaults {
		if _, ok := b.Defaults[k]; !ok {
			d.RemovedDefault = append(d.RemovedDefault, k)
		}
	}
	for _, s := range [][]string{d.AddedEnv, d.RemovedEnv, d.RenamedEnv, d.AddedDefault, d.RemovedDefault} {
		slices.Sort(s)
	}
	slices.SortFunc(d.ChangedDefault, func(x, y DefaultChange) int { return strings.Compare(x.Name, y.Name) })
	return d
}

func configAt(g *Git, commit, file string) (ConfigKeys, error) {
	if commit == "" {
		return parseConfig(nil), nil
	}
	src, _, err := g.Show(commit, file)
	if err != nil {
		return ConfigKeys{}, err
	}
	return parseConfig(src), nil
}
