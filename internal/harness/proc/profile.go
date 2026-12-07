package proc

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Profile is harness/profiles/<name>.env: KEY=value, '#' comments, "include <file>" (later lines
// override), ${NAME} placeholders filled by Expand; HSRUN_* keys configure hsrun, not the server.
type Profile struct {
	Name string
	Keys []string // first-definition order
	Vals map[string]string
}

var (
	keyRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// LoadProfile reads dir/<name>.env.
func LoadProfile(dir, name string) (*Profile, error) {
	p := &Profile{Name: name, Vals: map[string]string{}}
	if err := p.load(filepath.Join(dir, name+".env"), 0); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Profile) load(path string, depth int) error {
	if depth > 4 {
		return fmt.Errorf("profile %s: include depth", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("profile: %w", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "include "); ok {
			if err := p.load(filepath.Join(filepath.Dir(path), strings.TrimSpace(rest)), depth+1); err != nil {
				return err
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !keyRe.MatchString(k) {
			return fmt.Errorf("%s:%d: want KEY=value", path, n)
		}
		if _, seen := p.Vals[k]; !seen {
			p.Keys = append(p.Keys, k)
		}
		p.Vals[k] = v
	}
	return sc.Err()
}

// Meta returns an HSRUN_ setting.
func (p *Profile) Meta(key string) string { return p.Vals["HSRUN_"+key] }

// Expand returns the server env (HSRUN_ keys dropped) with placeholders filled from vars; an
// unknown placeholder is an error so a typo never reaches the server as a literal.
func (p *Profile) Expand(vars map[string]string) ([]string, error) {
	var env []string
	for _, k := range p.Keys {
		if strings.HasPrefix(k, "HSRUN_") {
			continue
		}
		var missing []string
		v := placeholderRe.ReplaceAllStringFunc(p.Vals[k], func(m string) string {
			name := m[2 : len(m)-1]
			val, ok := vars[name]
			if !ok {
				missing = append(missing, name)
			}
			return val
		})
		if len(missing) > 0 {
			return nil, fmt.Errorf("profile %s: %s uses unset ${%s}", p.Name, k, strings.Join(missing, "}, ${"))
		}
		env = append(env, k+"="+v)
	}
	return env, nil
}

// ServerKeys lists the keys that reach the server, sorted.
func (p *Profile) ServerKeys() []string {
	var ks []string
	for _, k := range p.Keys {
		if !strings.HasPrefix(k, "HSRUN_") {
			ks = append(ks, k)
		}
	}
	slices.Sort(ks)
	return ks
}
