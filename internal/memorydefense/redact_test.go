package memorydefense

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLabelsAreThePatterns(t *testing.T) {
	var labels []string
	for _, p := range patterns {
		labels = append(labels, p.label)
	}
	slices.Sort(labels)
	if !slices.Equal(labels, RedactionLabels) {
		t.Errorf("patterns %v\nlabels %v", labels, RedactionLabels)
	}
}

func TestApplyRedaction(t *testing.T) {
	ghp := "ghp_" + strings.Repeat("A", 36)
	for _, c := range []struct {
		name, in string
		exclude  []string
		want     Redaction
	}{
		{"clean", "Nothing to see, port 8080.", nil, Redaction{Content: "Nothing to see, port 8080."}},
		{"next to CJK", "凭证为" + ghp + "。", nil, Redaction{"凭证为[REDACTED:github_token]。", []string{"github_token"}, []Hit{{"github_token", "ghp_...AAAA"}}}},
		{"part of a longer token", "x" + ghp, nil, Redaction{Content: "x" + ghp}},
		{"excluded", ghp + " 219-09-9999", []string{"github_token"}, Redaction{ghp + " [REDACTED:ssn_us]", []string{"ssn_us"}, []Hit{{"ssn_us", "21...99"}}}},
		{"card after a year", "2026 4111 1111 1111 1111", nil, Redaction{"2026 [REDACTED:credit_card]", []string{"credit_card"}, []Hit{{"credit_card", "4111...1111"}}}},
		{"repeated digits", "0000 0000 0000 0000", nil, Redaction{Content: "0000 0000 0000 0000"}},
		{"card digits in a UUID", "4111-1111-1111-111111111111 41111111-1111-1111-1111-111111111111", nil,
			Redaction{Content: "4111-1111-1111-111111111111 41111111-1111-1111-1111-111111111111"}},
		{"PEM block names its group", "-----BEGIN PGP PRIVATE KEY BLOCK-----", nil,
			Redaction{"[REDACTED:private_key_pem]", []string{"private_key_pem"}, []Hit{{"private_key_pem", " B...CK"}}}},
		{"PEM without the group has no hit", "-----BEGIN RSA PRIVATE KEY-----", nil,
			Redaction{"[REDACTED:private_key_pem]", []string{"private_key_pem"}, nil}},
	} {
		if got := ApplyRedaction(c.in, c.exclude); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestScreen(t *testing.T) {
	const secret = "my ssn is 219-09-9999"
	rule := func(on, action string) Policy { return Policy{Enabled: true, Rules: []Rule{{On: on, Action: action}}} }
	if d := (Policy{Rules: rule(Detector, "block").Rules}).Screen(secret); d != nil {
		t.Errorf("disabled policy: %+v", d)
	}
	for _, p := range []Policy{{Enabled: true}, rule("other", "block"), rule(Detector, "allow")} {
		if d := p.Screen(secret); d != nil {
			t.Errorf("%+v: %+v", p, d)
		}
	}
	if d := rule(Detector, "block").Screen("hello"); d != nil {
		t.Errorf("clean text: %+v", d)
	}
	d := rule(Detector, "redact").Screen(secret)
	if d == nil || d.Redacted != "my ssn is [REDACTED:ssn_us]" || d.Message != "Sensitive data pattern matched: ssn_us" {
		t.Errorf("redact: %+v", d)
	}
	if d := rule(Detector, "block").Screen(secret); d == nil || d.Redacted != "" || d.Action != "block" {
		t.Errorf("block: %+v", d)
	}
}

func BenchmarkApplyRedaction(b *testing.B) {
	text := strings.Repeat("On 2026-03-01 the council of Tarnby met at 10:30 and paid invoice 4711 of 1250.50 marks. ", 1200)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		ApplyRedaction(text, nil)
	}
}
