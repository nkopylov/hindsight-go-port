//go:build oracle

package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func callAll(t *testing.T, fn string, args []map[string]any) []oracle.Result {
	t.Helper()
	p := oracletest.Pool(t, oracle.Options{})
	calls := make([]oracle.BatchCall, len(args))
	for i, a := range args {
		calls[i] = oracle.BatchCall{Fn: fn, Args: a}
	}
	res, err := p.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var uuidPieces = []string{"0", "1", "9", "a", "f", "F", "A", "g", "-", "-", "{", "}", "urn:", "uuid:", "0x", "0X", "_", "__",
	" ", "\t", "\x1c", "\u00a0", "\u2003", "+", "-", "\u0663", "\uff11", "\U0001d7ce", "\u00b2", "x", ":", "\x00", "\u0130"}

func genUUIDString(r *rand.Rand) string {
	hex := "0123456789abcdef"
	var b strings.Builder
	switch r.IntN(4) {
	case 0:
		for range 32 {
			b.WriteByte(hex[r.IntN(16)])
		}
		s := b.String()
		return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
	case 1:
		n := 28 + r.IntN(10)
		for range n {
			if r.IntN(6) == 0 {
				b.WriteString(uuidPieces[r.IntN(len(uuidPieces))])
			} else {
				b.WriteByte(hex[r.IntN(16)])
			}
		}
		return b.String()
	default:
		for range 32 {
			b.WriteByte(hex[r.IntN(16)])
		}
		s := []rune(b.String())
		for range 1 + r.IntN(3) {
			p := uuidPieces[r.IntN(len(uuidPieces))]
			at := r.IntN(len(s) + 1)
			s = append(s[:at], append([]rune(p), s[at:]...)...)
			if r.IntN(2) == 0 && len(s) > 1 {
				d := r.IntN(len(s))
				s = append(s[:d], s[d+1:]...)
			}
		}
		return string(s)
	}
}

func TestOracleParseUUID(t *testing.T) {
	r := oracletest.Rand(t)
	n := max(oracletest.N(), 10000)
	inputs := make([]string, n)
	args := make([]map[string]any, n)
	for i := range inputs {
		inputs[i] = genUUIDString(r)
		args[i] = map[string]any{"value": inputs[i]}
	}
	res := callAll(t, "operations.parse_uuid", args)
	bad, valid := 0, 0
	for i, s := range inputs {
		u, ok := ParseUUID(s)
		var want string
		wantOK := res[i].Err == nil
		if wantOK {
			valid++
			if err := json.Unmarshal(res[i].Raw, &want); err != nil {
				t.Fatal(err)
			}
		} else if res[i].Err.Class != "ValueError" {
			t.Fatalf("%q: oracle %v", s, res[i].Err)
		}
		if ok != wantOK || (ok && u.String() != want) {
			bad++
			if bad <= 10 {
				t.Errorf("ParseUUID(%q) = %v %v, Python %q %v", s, u, ok, want, res[i].Err)
			}
		}
	}
	t.Logf("operations.parse_uuid: %d cases (%d valid), %d mismatches", n, valid, bad)
}

var (
	statuses = []string{"completed", "failed", "cancelled", "processing", "pending"}
	errTexts = []*string{nil, ptr(""), ptr("  "), ptr("boom"), ptr(" boom\n"), ptr("other"), ptr("x\u2028"), ptr("ValueError: bad\n\nTraceback:\n...")}
	mdValues = []string{`{}`, `{"unit_ids_count": 3}`, `{"unit_ids_count": 2, "extraction_errors_count": 1, "extraction_errors_sample": ["e1"]}`,
		`{"unit_ids_count": "4", "extraction_errors_sample": "only"}`, `{"unit_ids_count": 1.9, "extraction_errors_count": true}`,
		`{"unit_ids_count": null, "extraction_errors_sample": ["a", 1, "b", "c", "d", "e", "f"]}`, `{"unit_ids_count": "x"}`,
		`{"unit_ids_count": [1]}`, `{"unit_ids_count": []}`, `[]`, `[1]`, `"s"`, `0`,
		`{"extraction_errors_sample": ["` + strings.Repeat("é", 600) + `"]}`, `{"unit_ids_count": " 7 ", "progress": {"stage": "x"}}`}
)

func ptr(s string) *string { return &s }

func TestOracleParentAggregation(t *testing.T) {
	r := oracletest.Rand(t)
	const parent = "12345678-1234-5678-1234-567812345678"
	var cases []map[string]any
	var siblingSets [][]Sibling
	var childMDs []string
	add := func(childMD string, parentExists bool, sib []Sibling) {
		rows := make([]map[string]any, len(sib))
		for i, s := range sib {
			rows[i] = map[string]any{"status": s.Status, "error_message": s.ErrorMessage, "result_metadata": s.ResultMetadata}
		}
		cases = append(cases, map[string]any{"child_id": "12345678-1234-5678-1234-567812345679",
			"child": map[string]any{"result_metadata": childMD, "bank_id": "b"}, "parent_exists": parentExists, "siblings": rows})
		siblingSets = append(siblingSets, sib)
		childMDs = append(childMDs, childMD)
	}
	linked := `{"parent_operation_id": "` + parent + `"}`
	// Every ordered combination of 2-3 children over the terminal and in-flight states.
	for n := 2; n <= 3; n++ {
		total := 1
		for range n {
			total *= 4
		}
		for k := range total {
			sib := make([]Sibling, n)
			x := k
			for i := range sib {
				sib[i] = Sibling{Status: statuses[x%4], ErrorMessage: errTexts[r.IntN(len(errTexts))], ResultMetadata: mdValues[r.IntN(3)]}
				x /= 4
			}
			add(linked, true, sib)
		}
	}
	for range max(oracletest.N(), 2000) {
		sib := make([]Sibling, r.IntN(5))
		for i := range sib {
			sib[i] = Sibling{Status: statuses[r.IntN(3)], ErrorMessage: errTexts[r.IntN(len(errTexts))], ResultMetadata: mdValues[r.IntN(len(mdValues))]}
		}
		childMD := linked
		switch r.IntN(12) {
		case 0:
			childMD = `{}`
		case 1:
			childMD = `{"parent_operation_id": "` + strings.ToUpper(parent) + `"}`
		case 2:
			childMD = `{"parent_operation_id": "{` + parent + `}"}`
		case 3:
			childMD = `{"parent_operation_id": "nope"}`
		case 4:
			childMD = `{"parent_operation_id": 5}`
		case 5:
			childMD = `[1]`
		case 6:
			childMD = `{"parent_operation_id": ""}`
		}
		add(childMD, r.IntN(8) != 0, sib)
	}
	res := callAll(t, "operations.maybe_update_parent", cases)
	bad := 0
	for i, c := range cases {
		if res[i].Err != nil {
			t.Fatalf("case %d: %v", i, res[i].Err)
		}
		var py struct {
			Calls [][]json.RawMessage `json:"calls"`
			Error *string             `json:"error"`
		}
		if err := json.Unmarshal(res[i].Raw, &py); err != nil {
			t.Fatal(err)
		}
		got := goAggregation(childMDs[i], c["parent_exists"].(bool), siblingSets[i])
		want := pyAggregation(py.Calls, py.Error)
		if got != want {
			bad++
			if bad <= 10 {
				t.Errorf("case %d (child %s, siblings %+v):\n Go     %s\n Python %s", i, childMDs[i], siblingSets[i], got, want)
			}
		}
	}
	t.Logf("operations.maybe_update_parent: %d cases, %d mismatches", len(cases), bad)
}

// goAggregation describes what MaybeUpdateParent does on the canned rows in the oracle's terms.
func goAggregation(childMD string, parentExists bool, siblings []Sibling) string {
	md, err := parseMetadata(childMD)
	if err != nil {
		return "error"
	}
	id, u, ok, err := parentOf(md)
	if err != nil {
		return "error"
	}
	if !ok {
		return "stop: child"
	}
	if !parentExists {
		return "stop: parent " + u.String()
	}
	filter, err := childFilter(id)
	if err != nil {
		return "error"
	}
	up, err := DecideParent(siblings)
	if err != nil {
		return "error after " + filter
	}
	if up == nil {
		return "no write " + filter
	}
	switch up.Status {
	case "failed":
		return fmt.Sprintf("write %s %s %s %q", filter, u, up.Status, up.ErrorMessage)
	case "cancelled":
		return fmt.Sprintf("write %s %s %s", filter, u, up.Status)
	}
	return fmt.Sprintf("write %s %s %s %s", filter, u, up.Status, up.Outcome)
}

func pyAggregation(calls [][]json.RawMessage, perr *string) string {
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	args := func(i int) []json.RawMessage {
		var a []json.RawMessage
		_ = json.Unmarshal(calls[i][1], &a)
		return a
	}
	var filter string
	if len(calls) >= 3 {
		filter = str(args(2)[1])
	}
	if perr != nil {
		if filter != "" {
			return "error after " + filter
		}
		return "error"
	}
	switch len(calls) {
	case 1:
		return "stop: child"
	case 2:
		return "stop: parent " + str(args(1)[0])
	case 3:
		return "no write " + filter
	}
	w := args(3)
	switch str(w[1]) {
	case "failed":
		return fmt.Sprintf("write %s %s %s %q", filter, str(w[0]), str(w[1]), str(w[2]))
	case "cancelled":
		return fmt.Sprintf("write %s %s %s", filter, str(w[0]), str(w[1]))
	}
	return fmt.Sprintf("write %s %s %s %s", filter, str(w[0]), str(w[1]), str(w[2]))
}

func TestOracleSummariseChildErrors(t *testing.T) {
	r := oracletest.Rand(t)
	n := max(oracletest.N(), 5000)
	sets := make([][]Sibling, n)
	args := make([]map[string]any, n)
	for i := range sets {
		sib := make([]Sibling, r.IntN(7))
		pairs := make([][]any, len(sib))
		for j := range sib {
			sib[j] = Sibling{Status: statuses[r.IntN(len(statuses))], ErrorMessage: errTexts[r.IntN(len(errTexts))]}
			pairs[j] = []any{sib[j].Status, sib[j].ErrorMessage}
		}
		sets[i], args[i] = sib, map[string]any{"siblings": pairs}
	}
	res := callAll(t, "operations.summarise_child_errors", args)
	bad := 0
	for i, sib := range sets {
		var want string
		if res[i].Err != nil {
			t.Fatal(res[i].Err)
		}
		_ = json.Unmarshal(res[i].Raw, &want)
		if got := SummariseChildErrorMessages(sib); got != want {
			bad++
			t.Errorf("%+v: Go %q, Python %q", sib, got, want)
		}
	}
	t.Logf("operations.summarise_child_errors: %d cases, %d mismatches", n, bad)
}

func TestOracleDetails(t *testing.T) {
	values := []string{`null`, `"content_written"`, `"refresh_failed_error"`, `"bogus"`, `1`, `["content_written"]`, `"Content_Written"`}
	reasons := []string{``, `null`, `"no_answer"`, `"delta_ops_failed"`, `"nope"`, `2`}
	types := []string{"refresh_mental_model", "retain", "consolidation"}
	var args []map[string]any
	var mds []*pyjson.OrderedMap
	for _, typ := range types {
		for _, o := range values {
			for _, rs := range reasons {
				text := `{"outcome": ` + o
				if rs != "" {
					text += `, "failure_reason": ` + rs
				}
				text += `}`
				if o == "null" && rs == "" {
					text = `{}`
				}
				v, err := pyjson.LoadsString(text)
				if err != nil {
					t.Fatal(err)
				}
				var md map[string]any
				_ = json.Unmarshal([]byte(text), &md)
				args = append(args, map[string]any{"operation_type": typ, "result_metadata": md})
				mds = append(mds, v.(*pyjson.OrderedMap))
			}
		}
	}
	res := callAll(t, "operations.details", args)
	for i, a := range args {
		if res[i].Err != nil {
			t.Fatal(res[i].Err)
		}
		d := OperationDetails(a["operation_type"].(string), mds[i])
		got := "null"
		if d != nil {
			b, _ := json.Marshal(map[string]any{"operation_type": "refresh_mental_model", "outcome": d.Outcome, "failure_reason": d.FailureReason})
			got = string(b)
		}
		var want any
		_ = json.Unmarshal(res[i].Raw, &want)
		wb, _ := json.Marshal(want)
		if got != string(wb) {
			t.Errorf("%v: Go %s, Python %s", a, got, wb)
		}
	}
	t.Logf("operations.details: %d cases", len(args))
}

func TestOracleMetadata(t *testing.T) {
	doc := "doc-1"
	outcome, reason := "content_written", "no_answer"
	counts := pyjson.NewOrderedMap()
	counts.Set("directives", int64(0))
	counts.Set("memories", int64(3))
	cases := []struct {
		cls    string
		kwargs map[string]any
		goMap  *pyjson.OrderedMap
	}{
		{"BatchRetainParentMetadata", map[string]any{"items_count": 3, "total_tokens": 900, "num_sub_batches": 2},
			BatchRetainParentMetadata{ItemsCount: 3, TotalTokens: 900, NumSubBatches: 2}.ToMap()},
		{"BatchRetainParentMetadata", map[string]any{"items_count": 1, "total_tokens": 9, "num_sub_batches": 1, "document_id": doc},
			BatchRetainParentMetadata{ItemsCount: 1, TotalTokens: 9, NumSubBatches: 1, DocumentID: &doc}.ToMap()},
		{"BatchRetainChildMetadata", map[string]any{"items_count": 2, "parent_operation_id": "p", "sub_batch_index": 1, "total_sub_batches": 2},
			BatchRetainChildMetadata{ItemsCount: 2, ParentOperationID: "p", SubBatchIndex: 1, TotalSubBatches: 2}.ToMap()},
		{"BatchRetainChildMetadata", map[string]any{"items_count": 2, "parent_operation_id": "p", "sub_batch_index": 2, "total_sub_batches": 2, "document_id": doc},
			BatchRetainChildMetadata{ItemsCount: 2, ParentOperationID: "p", SubBatchIndex: 2, TotalSubBatches: 2, DocumentID: &doc}.ToMap()},
		{"RetainMetadata", map[string]any{"items_count": 4}, RetainMetadata{ItemsCount: 4}.ToMap()},
		{"RetainExtractionErrors", map[string]any{}, RetainExtractionErrors{}.ToMap()},
		{"RetainExtractionErrors", map[string]any{"count": 2, "sample": []string{"a", "b"}}, RetainExtractionErrors{Count: 2, Sample: []string{"a", "b"}}.ToMap()},
		{"RetainOutcomeMetadata", map[string]any{"unit_ids_count": 5}, RetainOutcomeMetadata{UnitIDsCount: 5}.ToMap()},
		{"RetainOutcomeMetadata", map[string]any{"unit_ids_count": 5, "extraction_errors_count": 7, "extraction_errors_sample": []string{"1", "2", "3", "4", "5", "6", "7"}},
			RetainOutcomeMetadata{UnitIDsCount: 5, ExtractionErrorsCount: 7, ExtractionErrorsSample: []string{"1", "2", "3", "4", "5", "6", "7"}}.ToMap()},
		{"ConsolidationMetadata", map[string]any{}, ConsolidationMetadata{}.ToMap()},
		{"RefreshMentalModelMetadata", map[string]any{"mental_model_id": "mm"}, RefreshMentalModelMetadata{MentalModelID: "mm"}.ToMap()},
		{"RefreshMentalModelOutcomeMetadata", map[string]any{"content_len": 10, "populated_content": true},
			RefreshMentalModelOutcomeMetadata{ContentLen: 10, PopulatedContent: true}.ToMap()},
		{"RefreshMentalModelOutcomeMetadata", map[string]any{"content_len": 0, "populated_content": false, "based_on_counts": map[string]any{"memories": 3, "directives": 0},
			"delta_ops_applied": 1, "delta_ops_skipped": 2, "outcome": outcome, "failure_reason": reason},
			RefreshMentalModelOutcomeMetadata{BasedOnCounts: counts, DeltaOpsApplied: 1, DeltaOpsSkipped: 2, Outcome: &outcome, FailureReason: &reason}.ToMap()},
		{"RefreshMentalModelFailureMetadata", map[string]any{"outcome": "refresh_failed_error", "failure_reason": "unexpected_error"},
			RefreshMentalModelFailureMetadata{Outcome: "refresh_failed_error", FailureReason: "unexpected_error"}.ToMap()},
	}
	args := make([]map[string]any, len(cases))
	for i, c := range cases {
		args[i] = map[string]any{"cls": c.cls, "kwargs": c.kwargs}
	}
	res := callAll(t, "operations.metadata", args)
	for i, c := range cases {
		if res[i].Err != nil {
			t.Fatalf("%s: %v", c.cls, res[i].Err)
		}
		py, err := pyjson.Loads(res[i].Raw)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := pyjson.Dumps(py, pyjson.Options{})
		got, _ := pyjson.Dumps(c.goMap, pyjson.Options{})
		if got != want {
			t.Errorf("%s %v:\n Go     %s\n Python %s", c.cls, c.kwargs, got, want)
		}
	}
}
