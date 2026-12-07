package pg

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

func recallOracleCases(t *testing.T) int {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	if s := os.Getenv("HS_ORACLE_CASES"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("HS_ORACLE_CASES=%q: %v", s, err)
		}
		return n
	}
	return oracletest.N()
}

var tokenizePools = [][]rune{
	[]rune("abcxyzABCXYZ0123456789_ .,;:!?'\"-()[]{}@#$%^&*+=/\\|<>~`"),
	[]rune("абвгдеёжзийклмнопрстуфхцчшщъыьэюяАБВГДЕЁЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯ«»—–"),
	[]rune("äöüÄÖÜßẞéèêëçñøåæœÆŒİıǅǄǆΣσςΐﬁﬀ"),
	{0x300, 0x301, 0x302, 0x308, 0x30a, 0x327, 0x336, 0x36f, 0x20dd, 0x483, 0x488},
	{0x1f389, 0x1f469, 0x200d, 0x1f4bb, 0x1f3f3, 0xfe0f, 0x1f308, 0x1f44d, 0x1f3fd, 0x1f600, 0x200c, 0x200b, 0x2060, 0xfeff},
	{0x9, 0xa, 0xb, 0xc, 0xd, 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2000, 0x2007, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000},
	[]rune("²³¹½¼٣٤٥०१२৪௫١٢一二三中文日本語한국어ㄱ"),
}

func randQueryRune(r *rand.Rand) rune {
	if r.IntN(10) == 0 {
		for {
			c := rune(r.IntN(0x30000))
			if c < 0xd800 || c > 0xdfff {
				return c
			}
		}
	}
	p := tokenizePools[r.IntN(len(tokenizePools))]
	return p[r.IntN(len(p))]
}

func randQuery(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(80) {
		b.WriteRune(randQueryRune(r))
	}
	return b.String()
}

func TestOracleTokenizeQuery(t *testing.T) {
	n := recallOracleCases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	texts := make([]string, n)
	calls := make([]oracle.BatchCall, n)
	for i := range n {
		texts[i] = randQuery(r)
		calls[i] = oracle.BatchCall{Fn: "pyre.tokenize_query", Args: map[string]any{"text": texts[i]}}
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	mismatches, nonEmpty := 0, 0
	for i, want := range res {
		var py []string
		if want.Err == nil {
			err = json.Unmarshal(want.Raw, &py)
		}
		got := BM25Tokens(texts[i], true)
		if want.Err != nil || err != nil || !slices.Equal(py, got) {
			mismatches++
			if mismatches <= 20 {
				t.Errorf("tokenize_query(%q): python %s (%v), go %q", texts[i], want.Raw, want.Err, got)
			}
		}
		if len(got) > 0 {
			nonEmpty++
		}
	}
	t.Logf("%d cases, %d with tokens, %d mismatches", n, nonEmpty, mismatches)
}
