//go:build oracle

package memorydefense

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

const (
	alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	token = alnum + "_-"
	hexes = "0123456789abcdef"
)

// digits are zeros of decimal scripts; a digit of the script is the zero plus its value.
var zeros = []rune{'0', '0', '0', '0', '٠', '०', '０', '𝟎', '𝟬', '߀'}

func pick(r *rand.Rand, set string, n int) string {
	rs, out := []rune(set), make([]rune, n)
	for i := range out {
		out[i] = rs[r.IntN(len(rs))]
	}
	return string(out)
}

func digitsOf(r *rand.Rand, values []int) string {
	zero := zeros[r.IntN(len(zeros))]
	out := make([]rune, len(values))
	for i, v := range values {
		if r.IntN(20) == 0 {
			zero = zeros[r.IntN(len(zeros))]
		}
		out[i] = zero + rune(v)
	}
	return string(out)
}

func card(r *rand.Rand) string {
	n := 13 + r.IntN(4)
	v := make([]int, n)
	for i := range v {
		v[i] = r.IntN(10)
	}
	if r.IntN(8) == 0 {
		for i := range v {
			v[i] = v[0]
		}
	}
	if r.IntN(3) > 0 {
		for d := range 10 {
			v[n-1] = d
			if luhnCard(digitsOf(rand.New(rand.NewPCG(1, 1)), v)) {
				break
			}
		}
	}
	s := []rune(digitsOf(r, v))
	sep := pick(r, " -", 1)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && i%4 == 0 && sep != "" && r.IntN(5) > 0 {
			b.WriteString(sep)
		}
		b.WriteRune(c)
	}
	return b.String()
}

func uuidText(r *rand.Rand) string {
	set := hexes
	if r.IntN(2) == 0 {
		set = "0123456789"
	}
	return pick(r, set, 8) + "-" + pick(r, set, 4) + "-" + pick(r, set, 4) + "-" + pick(r, set, 4) + "-" + pick(r, set, 12)
}

func secret(r *rand.Rand) string {
	near := func(n int) int { return max(0, n-2+r.IntN(6)) }
	one := func(l ...string) string { return l[r.IntN(len(l))] }
	tok := func(prefix, set string, n int) func() string {
		return func() string { return prefix + pick(r, set, near(n)) }
	}
	gens := []func() string{
		tok("sk-ant-", token, 20), tok("sk-proj-", token, 48), tok("sk-admin-", token, 40), tok("sk-", token, 20),
		tok("AIza", token, 35), tok("ya29.", token, 20), tok("xai-", alnum, 40), tok("gsk_", alnum, 20),
		tok("hsk_", hexes, 32), tok("hsk_sys_", hexes, 32), func() string { return "hsk_" + pick(r, hexes, 32) + "_" + pick(r, hexes, near(8)) },
		tok("hf_", alnum, 30), tok("r8_", alnum, 30), tok("pplx-", alnum, 40), tok("dapi", alnum, 32),
		tok("AKIA", "ABCDEFGHIJKLMNOP0123456789", 16), tok("ASIA", "ABCDEFGHIJKLMNOP0123456789", 16),
		func() string {
			return one("aws", "AWS", "Aws", "awſ", "prod aws") + one("", "_", " my ", strings.Repeat("x", near(20)), "\n") + one("", "secret", "SECRET", "private", "ſecret") +
				one("", "_", "-", " ", " ") + one("access", "ACCESS") + one("", "_", " ") + one("key", "KEY", "Key") + one("", " ", "_") +
				one(":", "=", " = ") + one("", " ", "'", "\" ", "　") + pick(r, alnum+"/+=", near(40))
		},
		tok("dop_v1_", hexes, 64), tok("github_pat_", alnum+"_", 60), tok("ghp_", alnum, 36), tok("ghs_", alnum, 36),
		tok("ghu_", alnum, 36), tok("ghr_", alnum, 36), tok("gho_", alnum, 36), tok("glpat-", token, 20), tok("npm_", alnum, 30),
		tok("pypi-AgEIcHlwaS5vcmc", token, 20), tok("sk_live_", alnum, 20), tok("sk_test_", alnum, 20), tok("rk_live_", alnum, 20),
		func() string { return "sq0" + pick(r, "abcxyz", 3) + "-" + pick(r, token, near(22)) },
		func() string { return "access_token$production$" + pick(r, hexes, 16) + "$" + pick(r, hexes, near(32)) },
		func() string { return "xox" + pick(r, "abprz", 1) + "-" + pick(r, alnum+"-", near(10)) },
		func() string {
			return "https://hooks.slack.com/services/T" + pick(r, alnum, near(8)) + "/B" + pick(r, alnum, near(8)) + "/" + pick(r, alnum, near(20))
		},
		tok("SK", hexes, 32), tok("AC", hexes, 32),
		func() string { return "SG." + pick(r, token, 22) + "." + pick(r, token, near(43)) }, tok("key-", alnum, 32),
		func() string {
			return pick(r, "MNOP", 1) + pick(r, alnum, 23) + "." + pick(r, token, 6) + "." + pick(r, token, near(27))
		},
		func() string { return pick(r, "0123456789", near(9)) + ":" + pick(r, token, near(35)) }, tok("shpat_", hexes+"ABCDEF", 32),
		func() string {
			return one("postgres", "postgresql", "mysql", "mongodb", "mongodb+srv") + "://" + one("user", "", "пользователь", "a:b", "u v") + ":" +
				one("pw", "p@w", "p/w", "", "п") + "@" + one("db.example.com/x", "", "хост", "h t")
		},
		func() string {
			return "-----BEGIN " + one("", "RSA ", "EC ", "DSA ", "OPENSSH ", "PGP ", "FOO ") + "PRIVATE KEY" + one("", " BLOCK") + "-----"
		},
		func() string {
			return "eyJ" + pick(r, token, near(10)) + ".eyJ" + pick(r, token, near(10)) + "." + pick(r, token, near(10))
		},
		func() string {
			v := make([]int, 9)
			for i := range v {
				v[i] = r.IntN(10)
			}
			s := []rune(digitsOf(r, v))
			return string(s[:3]) + "-" + string(s[3:5]) + "-" + string(s[5:])
		},
	}
	switch r.IntN(4) {
	case 0:
		return card(r)
	case 1:
		return uuidText(r)
	}
	return gens[r.IntN(len(gens))]()
}

func text(r *rand.Rand) string {
	joins := []string{" ", " ", "", "\n", ".", ",", "_", "-", ":", "为", "é", "ж", "٣", "5", "a", ". ", " ", "😀", "3.", "/", "\""}
	var b strings.Builder
	for range 1 + r.IntN(6) {
		switch r.IntN(6) {
		case 0:
			b.WriteString([]string{"aws", "key: ", "паспорт", "2026 ", "port 8080 8081 ", "凭证为", "[REDACTED:ssn_us]", "v1.2"}[r.IntN(8)])
		default:
			b.WriteString(secret(r))
		}
		b.WriteString(joins[r.IntN(len(joins))])
	}
	return b.String()
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	type result struct {
		Content      string              `json:"content"`
		MatchedTypes []string            `json:"matched_types"`
		Hits         []map[string]string `json:"hits"`
	}
	const block = 100_000
	seen, bad := map[string]int{}, 0
	for left := oracletest.N(); left > 0; left -= block {
		n := min(left, block)
		texts, excludes := make([]string, n), make([][]string, n)
		calls := make([]oracle.BatchCall, n)
		for i := range n {
			texts[i], excludes[i] = text(r), []string{}
			for r.IntN(5) == 0 {
				excludes[i] = append(excludes[i], RedactionLabels[r.IntN(len(RedactionLabels))])
			}
			calls[i] = oracle.BatchCall{Fn: "defense.apply_redaction", Args: map[string]any{"content": texts[i], "exclude": excludes[i]}}
		}
		res, err := pool.CallMany(context.Background(), calls, 250)
		if err != nil {
			t.Fatal(err)
		}
		for i, w := range res {
			if w.Err != nil {
				t.Fatalf("%q: python raised %v", texts[i], w.Err)
			}
			want := result{}
			if err := json.Unmarshal(w.Raw, &want); err != nil {
				t.Fatal(err)
			}
			got := ApplyRedaction(texts[i], excludes[i])
			g := result{Content: got.Content, MatchedTypes: append([]string{}, got.MatchedTypes...), Hits: []map[string]string{}}
			for _, h := range got.Hits {
				g.Hits = append(g.Hits, map[string]string{"detector": h.Detector, "preview": h.Preview})
			}
			for _, l := range g.MatchedTypes {
				seen[l]++
			}
			if !reflect.DeepEqual(g, want) {
				if bad++; bad <= 5 {
					t.Errorf("%q exclude %v\n py %+v\n go %+v", texts[i], excludes[i], want, g)
				}
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d mismatches", bad)
	}
	if oracletest.N() >= 10_000 {
		for _, l := range RedactionLabels {
			if seen[l] < 10 {
				t.Errorf("%s matched only %d times", l, seen[l])
			}
		}
	}
	t.Logf("%d cases, matches per label %v", oracletest.N(), seen)
}
