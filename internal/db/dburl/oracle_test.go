//go:build oracle

package dburl

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type pyAnswer struct {
	Libpq json.RawMessage `json:"libpq"`
	Pg0   json.RawMessage `json:"pg0"`
	App   json.RawMessage `json:"app"`
}

type pyPg0 struct {
	IsPg0    bool        `json:"is_pg0"`
	Instance *string     `json:"instance"`
	Port     *int        `json:"port"`
	Username *string     `json:"username"`
	Password *string     `json:"password"`
	Config   [][2]string `json:"config"`
}

var fragments = []string{
	"postgresql", "postgres", "postgresql+asyncpg", "postgres+asyncpg", "POSTGRESQL", "mysql", "pg0", "pg0:", "pg0?",
	"pg0://", "://", ":", "//", "/", "?", "#", "&", "=", "@", "%", "%2", "%20", "%3D", "%26", "%C3%A9", "%E2%82", "%FF",
	"%zz", "+", " ", "\t", "\n", "ssl", "sslmode", "require", "application_name", "max_connections", "300", "user",
	"pw", "host", "5432", "db", "é", "Ж", "😀", "[", "]", "[::1]", "[fe80::1%25en0]", "[v1.x]", "[1.2.3.4]", ";", "~",
	"_", "-", ".", ",", "*", "'", "\"", "\\", "\x00", "\x1f",
}

func genURL(r *rand.Rand) string {
	var b strings.Builder
	switch r.IntN(4) {
	case 0:
		b.WriteString([]string{"postgresql://", "postgresql+asyncpg://", "postgres://", "pg0://", "pg0?"}[r.IntN(5)])
	case 1:
		b.WriteString("postgresql://u:p@h:5432/db?")
	}
	for range r.IntN(10) {
		b.WriteString(fragments[r.IntN(len(fragments))])
	}
	return b.String()
}

func runReference(t *testing.T, urls []string) []pyAnswer {
	t.Helper()
	py := os.Getenv("REF_PY")
	if py == "" {
		py = filepath.Join("..", "..", "..", ".venv-ref", "bin", "python")
	}
	in, err := json.Marshal(urls)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-I", filepath.Join("testdata", "oracle.py"))
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("reference: %v\n%s", err, stderr.String())
	}
	var answers []pyAnswer
	if err := json.Unmarshal(out, &answers); err != nil {
		t.Fatal(err)
	}
	return answers
}

func isError(m json.RawMessage) bool { return bytes.HasPrefix(m, []byte(`{"error"`)) }

// TestOracle compares ToLibpqURL, ParsePg0URL and ApplicationName with the reference functions on
// generated URLs. Netlocs with non-ASCII characters are not generated (no NFKC netloc check).
func TestOracle(t *testing.T) {
	r, n := oracletest.Rand(t), oracletest.N()
	urls := make([]string, 0, n)
	for len(urls) < n {
		u := genURL(r)
		if p, err := split(u); err == nil && strings.IndexFunc(p.netloc, func(c rune) bool { return c >= 0x80 }) >= 0 {
			continue
		}
		urls = append(urls, u)
	}
	answers := runReference(t, urls)
	bad, changed, raised, pg0, ports := 0, 0, 0, 0, 0
	for i, u := range urls {
		a := answers[i]
		got, err := ToLibpqURL(u)
		var want string
		if isError(a.Libpq) {
			if err == nil {
				bad++
				t.Errorf("ToLibpqURL(%q) = %q, reference raised %s", u, got, a.Libpq)
			}
		} else if jerr := json.Unmarshal(a.Libpq, &want); jerr != nil || err != nil || got != want {
			bad++
			t.Errorf("ToLibpqURL(%q) = %q, %v; reference %q", u, got, err, want)
		}

		if err == nil && got != u {
			changed++
		}
		if isError(a.Libpq) {
			raised++
		}
		p, err := ParsePg0URL(u)
		if p.IsPg0 {
			pg0++
		}
		if p.Port != nil || isError(a.Pg0) {
			ports++
		}
		if isError(a.Pg0) {
			if err == nil {
				bad++
				t.Errorf("ParsePg0URL(%q) = %+v, reference raised %s (case %d)", u, p, a.Pg0, i)
			}
		} else {
			var w pyPg0
			if jerr := json.Unmarshal(a.Pg0, &w); jerr != nil {
				t.Fatal(jerr)
			}
			g := pyPg0{IsPg0: p.IsPg0, Port: p.Port, Username: p.Username, Password: p.Password, Config: p.Config}
			if p.IsPg0 {
				g.Instance = &p.Instance
			}
			if err != nil || !reflect.DeepEqual(g, w) {
				bad++
				t.Errorf("ParsePg0URL(%q) = %+v, %v; reference %s", u, p, err, a.Pg0)
			}
		}

		var wantApp *string
		if !isError(a.App) {
			_ = json.Unmarshal(a.App, &wantApp)
		}
		if gotApp := ApplicationName(u); (wantApp == nil && gotApp != "") || (wantApp != nil && *wantApp != gotApp) {
			bad++
			t.Errorf("ApplicationName(%q) = %q; reference %s", u, gotApp, a.App)
		}
		if bad > 20 {
			t.FailNow()
		}
	}
	t.Logf("dburl: %d cases (%d rewritten, %d raising, %d pg0, %d with a port), %d mismatches", len(urls), changed, raised, pg0, ports, bad)
}
