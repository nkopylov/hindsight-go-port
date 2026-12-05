package pyfmt

import (
	"errors"
	"testing"
)

func TestEscapeForPrompt(t *testing.T) {
	cases := map[string]string{
		"{x}":     "{{x}}",
		"{{y}}":   "{{y}}",
		"{{{c}}}": "{{{c}}}",
		"a}b{":    "a}}b{{",
		"}}}":     "}}}",
		"{ {":     "{{ {{",
		"{é}}":    "{{é}}",
		"":        "",
	}
	for in, want := range cases {
		if got := EscapeForPrompt(in); got != want {
			t.Errorf("EscapeForPrompt(%q) = %q, want %q", in, got, want)
		}
	}
}

// An escaped value keeps its doubled braces; escaped text concatenated into a template is
// unescaped by the later Format, and a run of three braces raises KeyError.
func TestEscapeFormatAsymmetry(t *testing.T) {
	if got, err := Format("{m}", nil, map[string]any{"m": EscapeForPrompt("{x}")}); err != nil || got != "{{x}}" {
		t.Errorf("value: %q, %v", got, err)
	}
	if got, err := Format("M: "+EscapeForPrompt("{{y}}"), nil, nil); err != nil || got != "M: {y}" {
		t.Errorf("concatenated: %q, %v", got, err)
	}
	_, err := Format("M: "+EscapeForPrompt("{{{c}}}"), nil, nil)
	var pe *Error
	if !errors.As(err, &pe) || pe.Class != "KeyError" || pe.Msg != "'c'" {
		t.Errorf("triple braces: %v", err)
	}
}
