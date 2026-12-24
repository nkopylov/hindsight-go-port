package router

import (
	"maps"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
)

// TestMatchIsTheRegex compares match with the reference's pattern on paths built to be near misses.
func TestMatchIsTheRegex(t *testing.T) {
	type route struct {
		re *regexp.Regexp
		c  compiled
	}
	var routes []route
	var words []string
	paths := []string{"/x/{a:path}/y/{b:path}/y", "/x/{a:path}/{b}", "/{a:path}", "/x/{a}"}
	for _, r := range httpapi.Routes {
		paths = append(paths, r.Path)
	}
	for _, p := range paths {
		pyRe, parts, err := compilePath(p)
		if err != nil {
			t.Fatal(err)
		}
		re := regexp.MustCompile(strings.TrimSuffix(pyRe, "$") + `\n?\z`)
		routes = append(routes, route{re, compiled{parts: parts}})
		words = append(words, strings.Split(p, "/")...)
	}
	odd := []string{"", "\n", "a\nb", "é", "\xff", "file", "chunks", "y", "history", "chunks\n", "passages", "a b", "."}
	r := rand.New(rand.NewPCG(7, 8))
	matched := 0
	check := func(s string) {
		for i, x := range routes {
			m := x.re.FindStringSubmatch(s)
			var values [maxParams]string
			if got := match(x.c.parts, s, values[:]); got != (m != nil) {
				t.Fatalf("%s on %q: %v, the regex says %v", paths[i], s, got, m != nil)
			}
			if m == nil {
				continue
			}
			matched++
			want := map[string]string{}
			for j, name := range x.re.SubexpNames() {
				if name != "" {
					want[name] = m[j]
				}
			}
			if got := x.c.params(&values); !maps.Equal(got, want) {
				t.Fatalf("%s on %q: %q, want %q", paths[i], s, got, want)
			}
		}
	}
	for range 20000 {
		segments := strings.Split(paths[r.IntN(len(paths))], "/")
		for i, s := range segments {
			if strings.HasPrefix(s, "{") || r.IntN(12) == 0 {
				segments[i] = odd[r.IntN(len(odd))]
				if r.IntN(3) == 0 {
					segments[i] += "/" + words[r.IntN(len(words))]
				}
			}
		}
		s := strings.Join(segments, "/")
		if r.IntN(8) == 0 {
			s += []string{"\n", "/", "\n\n", "/file", "/chunks"}[r.IntN(5)]
		}
		check(s)
	}
	if matched < 5000 {
		t.Fatalf("only %d matches", matched)
	}
}

func BenchmarkMatch(b *testing.B) {
	rt, err := New(httpapi.Routes, "")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		rt.Match("POST", "/v1/default/banks/b1/memories/recall", "", "http", "localhost", "")
	}
}
