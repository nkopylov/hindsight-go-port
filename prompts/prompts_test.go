package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
)

func TestEmbeddedFilesMatchLock(t *testing.T) {
	raw, err := FS.ReadFile("manifest.lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Files map[string]struct {
			Bytes  int    `json:"bytes"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	n := 0
	err = fs.WalkDir(FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".txt") {
			return err
		}
		n++
		want, ok := lock.Files["prompts/"+path]
		if !ok {
			t.Errorf("%s: not in manifest.lock.json", path)
			return nil
		}
		b, _ := FS.ReadFile(path)
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != want.SHA256 || len(b) != want.Bytes {
			t.Errorf("%s: sha256 %s, %d bytes; lock has %s, %d bytes", path, got, len(b), want.SHA256, want.Bytes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path := range lock.Files {
		if strings.HasPrefix(path, "prompts/retain/") || strings.HasPrefix(path, "prompts/consolidation/") ||
			strings.HasPrefix(path, "prompts/delta/") ||
			strings.HasPrefix(path, "prompts/reflect/") && strings.HasSuffix(path, ".txt") {
			if _, err := FS.ReadFile(strings.TrimPrefix(path, "prompts/")); err != nil {
				t.Errorf("%s: in the lock but not embedded", path)
			}
		}
	}
	if n == 0 {
		t.Fatal("no embedded prompt files")
	}
}
