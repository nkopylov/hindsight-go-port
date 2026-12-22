package remote

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// CloudKey is key, or without one the Hindsight Cloud key `hindsight-admin cloud login` of the
// original saved, or "".
func CloudKey(key *string) string {
	if key != nil && *key != "" {
		return *key
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".hindsight", "cloud", "credentials.json"))
	if err != nil {
		return ""
	}
	var saved struct {
		APIKey string `json:"api_key"`
	}
	if json.Unmarshal(data, &saved) != nil {
		return ""
	}
	return saved.APIKey
}
