package cloudkey

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOrSaved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	own := "own"
	if got := OrSaved(nil); got != "" {
		t.Errorf("without a file: %q", got)
	}
	dir := filepath.Join(home, ".hindsight", "cloud")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{`{"api_key": "saved"}`: "saved", `{"api_key": 3}`: "", `[]`: "", `{`: "", `{}`: ""} {
		if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := OrSaved(nil); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
		if got := OrSaved(&own); got != own {
			t.Errorf("own key: %q", got)
		}
	}
}
