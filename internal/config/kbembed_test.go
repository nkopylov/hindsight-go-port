package config

import (
	"strings"
	"testing"
)

func TestKBEmbedExcludeTagsMustBeAPattern(t *testing.T) {
	const name = "HINDSIGHT_API_KB_EMBED_EXCLUDE_TAGS"
	base := []string{"HINDSIGHT_API_LLM_PROVIDER=mock"}
	for value, want := range map[string]string{"": "", `^(draft|private:.*)$`: `^(draft|private:.*)$`} {
		c, err := Load(append(base, name+"="+value))
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		got := ""
		if p := c.Static.KBEmbedExcludeTags; p != nil {
			got = *p
		}
		if got != want {
			t.Errorf("%q: got %q", value, got)
		}
	}
	if _, err := Load(append(base, name+"=(draft")); err == nil || !strings.Contains(err.Error(), name+" is not a valid regular expression") {
		t.Fatalf("(draft: %v", err)
	}
}
