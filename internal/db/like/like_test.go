package like

import "testing"

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{"": "", "abc": "abc", "%": "!%", "_": "!_", "!": "!!", "a!%_b": "a!!!%!_b", "*": "*"} {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
	}
}
