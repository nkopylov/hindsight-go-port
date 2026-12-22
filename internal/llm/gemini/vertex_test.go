package gemini

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVertexEndpoint(t *testing.T) {
	const path = "/v1beta1/projects/p/locations/"
	const model = "/publishers/google/models/m:generateContent"
	for region, want := range map[string]string{
		"":             "https://us-central1-aiplatform.googleapis.com" + path + "us-central1" + model,
		"europe-west4": "https://europe-west4-aiplatform.googleapis.com" + path + "europe-west4" + model,
		"global":       "https://aiplatform.googleapis.com" + path + "global" + model,
		"us":           "https://aiplatform.us.rep.googleapis.com" + path + "us" + model,
		"eu":           "https://aiplatform.eu.rep.googleapis.com" + path + "eu" + model,
	} {
		l, err := New(Options{Model: "google/m", Vertex: &Vertex{Project: "p", Region: region}})
		if err != nil {
			t.Fatal(err)
		}
		if l.endpoint != want {
			t.Errorf("region %q:\n got %s\nwant %s", region, l.endpoint, want)
		}
	}
}

func TestVertexKeyFileErrors(t *testing.T) {
	user := filepath.Join(t.TempDir(), "user.json")
	if err := os.WriteFile(user, []byte(`{"type": "authorized_user"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"missing.json", user} {
		_, err := New(Options{Model: "m", Vertex: &Vertex{Project: "p", KeyFile: file}})
		if err == nil || !strings.HasPrefix(err.Error(), "HINDSIGHT_API_LLM_VERTEXAI_SERVICE_ACCOUNT_KEY: ") {
			t.Errorf("%s: got %v", file, err)
		}
	}
}
