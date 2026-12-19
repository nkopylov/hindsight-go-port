package tools

import "testing"

func TestSessionToolsRegistered(t *testing.T) {
	for _, name := range []string{"list_sessions", "search_sessions", "get_session"} {
		if !Ported(name) {
			t.Errorf("%s has no body", name)
		}
	}
}
