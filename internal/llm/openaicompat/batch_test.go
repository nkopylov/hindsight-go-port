package openaicompat

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBatchFailedRequests(t *testing.T) {
	const refused = `{"custom_id": "chunk_0", "response": {"status_code": 400, "body": {"error": {"message": "no temperature"}}}, "error": null}`
	output := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/batches/b":
			_, _ = io.WriteString(w, `{"id": "b", "status": "completed", "error_file_id": "bad"`+output+`}`)
		case "/v1/files/bad/content":
			_, _ = io.WriteString(w, refused+"\n")
		case "/v1/files/good/content":
			_, _ = io.WriteString(w, `{"custom_id": "chunk_1", "response": {"body": {"choices": [{"message": {"content": "x"}}]}}}`)
		}
	}))
	defer srv.Close()
	l, err := New(Options{Provider: "openai", APIKey: "k", BaseURL: srv.URL + "/v1", Model: "gpt-6-luna"})
	if err != nil {
		t.Fatal(err)
	}
	const reason = "{'message': 'no temperature'}"
	if _, err := l.BatchResults(context.Background(), "b"); err == nil || err.Error() != "Batch b has no output file: chunk_0: "+reason {
		t.Errorf("all failed: %v", err)
	}
	output = `, "output_file_id": "good"`
	r, err := l.BatchResults(context.Background(), "b")
	if err != nil || len(r) != 2 || r[0].CustomID != "chunk_1" || r[0].Error != "" || r[1].CustomID != "chunk_0" || r[1].Error != reason {
		t.Errorf("one failed: %+v, %v", r, err)
	}
	if !l.BatchDropsTemperature() {
		t.Error("gpt-6-luna gets a temperature")
	}
}
