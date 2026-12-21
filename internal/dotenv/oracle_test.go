//go:build oracle

package dotenv

import (
	"context"
	"flag"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

var oracleN = flag.Int("oracle.n", 5000, "random .env files")

var pieces = []string{"A", "B", "KEY", "export ", "export", "=", "=", "=", "=", " ", "\t", "\n", "\n", "\n", "\r\n", "\r", "#", " #", "'", "'", "\"", "\"",
	"\\", "\\n", "\\'", "\\\"", "$", "${A}", "${B:-d}", "${NOPE:-x y}", "${NOPE}", "${A:x}", "${", "}", ":-", "value", "x y", "Ж", "\u00a0", "\x1c", "\u2028", "\ufeff", "/", ","}

func TestOracleLoad(t *testing.T) {
	p, err := oracle.Start(oracle.Options{Procs: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r := rand.New(rand.NewPCG(1, 2))
	set := 0
	for i := range *oracleN {
		var b strings.Builder
		for range 1 + r.IntN(25) {
			if r.IntN(4) == 0 {
				b.WriteString([]string{"\nA=", "\nB=\"", "\nKEY='", "\nA=${B} "}[r.IntN(4)])
			}
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		text := b.String()
		env := map[string]any{"PATH": "/bin", "A": "old a"}
		var want map[string]string
		pyErr := p.CallInto(context.Background(), "dotenv.load", map[string]any{"text": text, "env": env}, &want)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		got, _, err := Apply(dir, []string{"PATH=/bin", "A=old a"})
		if (err != nil) != (pyErr != nil) {
			t.Fatalf("case %d %q: Go %v, Python %v", i, text, err, pyErr)
		}
		if err != nil {
			continue
		}
		m := map[string]string{}
		for _, kv := range got {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
		if !reflect.DeepEqual(m, want) {
			t.Fatalf("case %d %q:\nGo     %q\nPython %q", i, text, m, want)
		}
		if len(m) > 2 {
			set++
		}
	}
	t.Logf("%d files, %d set a new variable", *oracleN, set)
}
