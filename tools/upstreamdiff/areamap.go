package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Area is one port area of harness/upstream/area-map.yaml.
type Area struct {
	Go    []string `yaml:"go" json:"go"`
	Prod  bool     `yaml:"prod" json:"prod"`
	Scope string   `yaml:"scope" json:"scope"`
	Notes string   `yaml:"notes" json:"notes"`
}

type fileRule struct {
	Path string `yaml:"path"`
	Area string `yaml:"area"`
	re   *regexp.Regexp
}

type unmappedRule struct {
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
	re     *regexp.Regexp
}

// AreaMap maps upstream paths to port areas.
type AreaMap struct {
	ServerRoot string            `yaml:"server_root"`
	Extra      map[string]string `yaml:"extra"`
	Areas      map[string]Area   `yaml:"areas"`
	Files      []fileRule        `yaml:"files"`
	Unmapped   []unmappedRule    `yaml:"unmapped"`
}

var scopes = map[string]bool{"port": true, "d9": true, "python-only": true, "client": true}

// LoadAreaMap reads and validates an area map.
func LoadAreaMap(path string) (*AreaMap, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m AreaMap
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if m.ServerRoot == "" || m.Extra["hermes"] == "" || m.Extra["openapi"] == "" {
		return nil, fmt.Errorf("%s: server_root, extra.hermes and extra.openapi are required", path)
	}
	for id, a := range m.Areas {
		if !scopes[a.Scope] {
			return nil, fmt.Errorf("%s: area %s: scope %q", path, id, a.Scope)
		}
	}
	for _, id := range []string{"hermes-plugin", "openapi"} {
		if _, ok := m.Areas[id]; !ok {
			return nil, fmt.Errorf("%s: area %s is required", path, id)
		}
	}
	for i := range m.Files {
		r := &m.Files[i]
		if _, ok := m.Areas[r.Area]; !ok {
			return nil, fmt.Errorf("%s: files[%d] %s: unknown area %q", path, i, r.Path, r.Area)
		}
		r.re = globRE(r.Path)
	}
	for i := range m.Unmapped {
		r := &m.Unmapped[i]
		if r.Reason == "" {
			return nil, fmt.Errorf("%s: unmapped %s: no reason", path, r.Path)
		}
		r.re = globRE(r.Path)
	}
	return &m, nil
}

// globRE compiles a path glob: `*` and `?` stay within a segment, `**` crosses segments.
func globRE(g string) *regexp.Regexp {
	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case strings.HasPrefix(g[i:], "**/"):
			sb.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			sb.WriteString(".*")
			i++
		case c == '*':
			sb.WriteString("[^/]*")
		case c == '?':
			sb.WriteString("[^/]")
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	sb.WriteString("$")
	return regexp.MustCompile(sb.String())
}

// Placement is where a repository path lands.
type Placement struct {
	Area   string // "" when unmapped or unknown
	Reason string // unmapped reason
	Known  bool
}

// Place classifies a repository-relative path.
func (m *AreaMap) Place(repoPath string) Placement {
	if repoPath == m.Extra["openapi"] {
		return Placement{Area: "openapi", Known: true}
	}
	if repoPath == m.Extra["hermes"] || strings.HasPrefix(repoPath, m.Extra["hermes"]+"/") {
		return Placement{Area: "hermes-plugin", Known: true}
	}
	rel, ok := m.Rel(repoPath)
	if !ok {
		return Placement{}
	}
	for _, r := range m.Files {
		if r.re.MatchString(rel) {
			return Placement{Area: r.Area, Known: true}
		}
	}
	for _, r := range m.Unmapped {
		if r.re.MatchString(rel) {
			return Placement{Reason: r.Reason, Known: true}
		}
	}
	return Placement{}
}

// Rel is the path relative to the server root.
func (m *AreaMap) Rel(repoPath string) (string, bool) {
	return strings.CutPrefix(repoPath, m.ServerRoot+"/")
}
