package specdiff

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

const (
	specPath   = "../../../testdata/openapi/served.json"
	routesPath = "../../../docs/routes.tsv"
)

func load(t *testing.T) (*Spec, []Route) {
	t.Helper()
	s, err := LoadSpec(specPath)
	if err != nil {
		t.Fatal(err)
	}
	r, err := LoadRoutes(routesPath)
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}

func TestRepoRoutesComplete(t *testing.T) {
	s, r := load(t)
	if len(s.keys) != 145 {
		t.Errorf("%d spec operations, want 145", len(s.keys))
	}
	if v := Completeness(s, r); len(v) > 0 {
		t.Fatalf("violations:\n%s", strings.Join(v, "\n"))
	}
}

func TestCompletenessCatchesGaps(t *testing.T) {
	s, r := load(t)
	var cut []Route
	for _, x := range r {
		if x.Path == "/v1/default/banks/{bank_id}/stats" {
			continue
		}
		if x.Path == "/health" {
			x.Status = "done"
		}
		cut = append(cut, x)
	}
	cut = append(cut, Route{Methods: []string{"GET"}, Path: "/v1/default/extra", InSchema: true, Status: "implemented", Line: 999})
	v := strings.Join(Completeness(s, cut), "\n")
	for _, want := range []string{"spec GET /v1/default/banks/{bank_id}/stats: no routes.tsv row",
		`status "done"`, "GET /v1/default/extra: in_schema=true but not in the spec"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in:\n%s", want, v)
		}
	}
}

const versionBody = `{"api_version":"1.3.0","features":{"audit_log":false,"bank_config_api":true,"bank_llm_health":false,"document_export_api":false,"document_import_api":false,"file_upload_api":false,"knowledge_banks":false,"llm_trace":false,"mcp":false,"observations":true,"sessions":false,"store_document_text":true,"worker":false}}`

func obs(path string, status int, body string, query ...string) *httpdiff.Observation {
	o := &httpdiff.Observation{ID: "x", Side: "B", Kind: "go", Method: "GET", Path: path, Status: status, Query: query,
		Headers: map[string]string{}}
	if body != "" {
		o.Body = []byte(body)
	}
	return o
}

func TestObservationsGood(t *testing.T) {
	s, r := load(t)
	ignored := obs("/version", 200, versionBody, "foo")
	ignored.Headers["x-ignored-params"] = "foo"
	os := []*httpdiff.Observation{
		obs("/version", 200, versionBody),
		ignored,
		obs("/v1/default/banks/b1/stats", 404, `{"detail":"Bank 'b1' not found"}`),
		obs("/v1/default/banks", 422, `{"detail":[{"type":"int_parsing","loc":["query","limit"],"msg":"m","input":"x"}]}`, "limit"),
		obs("/v1/default/banks", 422, `{"detail":"refused by the route"}`),
		obs("/v1/default/banks", 500, `oops`),
		obs("/nowhere", 404, `{"detail":"Not Found"}`),
	}
	v, st := CheckObservations(s, r, os, nil)
	if len(v) > 0 {
		t.Fatalf("violations:\n%s", strings.Join(v, "\n"))
	}
	if st.Checked != 6 || st.Unrouted != 1 || st.Validated != 3 {
		t.Errorf("stats %+v", st)
	}
}

func TestObservationsCorrupted(t *testing.T) {
	s, r := load(t)
	ignoredDeclared := obs("/v1/default/banks", 200, `{"banks":[],"total":0,"limit":100,"offset":0}`, "limit")
	ignoredDeclared.Headers["x-ignored-params"] = "limit"
	cases := []struct {
		o    *httpdiff.Observation
		want string
	}{
		{obs("/version", 200, strings.Replace(versionBody, `"worker":false`, `"worker":false,"extra":1`, 1)), `key "extra" not in the schema (FeaturesInfo)`},
		{obs("/version", 200, `{"api_version":"1.3.0"}`), "schema:"},
		{obs("/version", 200, `{"api_version":1,"features":{}}`), "schema:"},
		{obs("/version", 201, versionBody), "status not declared"},
		{obs("/version", 409, `{"error":"x"}`), "error body has no detail"},
		{obs("/version", 200, versionBody, "foo"), `undeclared query parameter "foo"`},
		{ignoredDeclared, `declared query parameter "limit" reported`},
	}
	for _, c := range cases {
		v, _ := CheckObservations(s, r, []*httpdiff.Observation{c.o}, nil)
		if !strings.Contains(strings.Join(v, "\n"), c.want) {
			t.Errorf("want %q, got:\n%s", c.want, strings.Join(v, "\n"))
		}
	}
}

func TestCheckOnlySelectedStatuses(t *testing.T) {
	s, r := load(t)
	bad := obs("/version", 201, versionBody)
	if v, _ := CheckObservations(s, r, []*httpdiff.Observation{bad}, []string{"stub-501"}); len(v) != 0 {
		t.Errorf("implemented route checked under -check stub-501: %v", v)
	}
}

func TestOpenRowsMatchReference(t *testing.T) {
	b, err := os.ReadFile("../../../reference/hindsight-api-slim/hindsight_api/api/http.py")
	if err != nil {
		t.Skip(err)
	}
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^class (\w+)\(OpenRowModel\)`).FindAllStringSubmatch(string(b), -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	if !slices.Equal(got, OpenRows) {
		t.Errorf("OpenRowModel subclasses %v, OpenRows %v", got, OpenRows)
	}
}
