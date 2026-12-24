// Package cloudkey finds the Hindsight Cloud key of this machine.
package cloudkey

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// OrSaved is key, or without one the Hindsight Cloud key `hindsight-admin cloud login` saved, or "".
func OrSaved(key *string) string {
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
