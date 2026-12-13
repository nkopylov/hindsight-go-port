package memorydefense

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// asciiToken is body standing alone as an ASCII token: letters, digits and underscores of other
// scripts next to it do not hide it, as \b would let them.
func asciiToken(body string) *pyre.Regexp {
	return pyre.MustCompile(`(?<![A-Za-z0-9_])` + body + `(?![A-Za-z0-9_])`)
}

// patterns run in this order: a more specific prefix comes before the general one it shares.
var patterns = []struct {
	label string
	re    *pyre.Regexp
}{
	{"anthropic_key", asciiToken(`sk-ant-[A-Za-z0-9_-]{20,}`)},
	{"openai_project_key", asciiToken(`sk-proj-[A-Za-z0-9_-]{48,}`)},
	{"openai_admin_key", asciiToken(`sk-admin-[A-Za-z0-9_-]{40,}`)},
	{"openai_key", asciiToken(`sk-[A-Za-z0-9_-]{20,}`)},
	{"google_api_key", asciiToken(`AIza[0-9A-Za-z_-]{35}`)},
	{"google_oauth_token", asciiToken(`ya29\.[0-9A-Za-z_-]{20,}`)},
	{"xai_key", asciiToken(`xai-[A-Za-z0-9]{40,}`)},
	{"groq_key", asciiToken(`gsk_[A-Za-z0-9]{20,}`)},
	{"hindsight_key", asciiToken(`hsk_(?:sys_)?[0-9a-f]{32}(?:_[0-9a-f]{8,})?`)},
	{"huggingface_token", asciiToken(`hf_[A-Za-z0-9]{30,}`)},
	{"replicate_token", asciiToken(`r8_[A-Za-z0-9]{30,}`)},
	{"perplexity_key", asciiToken(`pplx-[A-Za-z0-9]{40,}`)},
	{"databricks_token", asciiToken(`dapi[A-Za-z0-9]{32}`)},
	{"aws_access_key", asciiToken(`AKIA[0-9A-Z]{16}`)},
	{"aws_session_token", asciiToken(`ASIA[0-9A-Z]{16}`)},
	{"aws_secret_key", pyre.MustCompile(`(?i)aws(.{0,20})?(secret|private)?[\s_-]?access[\s_-]?key[\s_-]?[:=][\s\"']*([A-Za-z0-9/+=]{40})`)},
	{"digitalocean_token", asciiToken(`dop_v1_[a-f0-9]{64}`)},
	{"github_fg_pat", asciiToken(`github_pat_[A-Za-z0-9_]{60,}`)},
	{"github_token", asciiToken(`ghp_[A-Za-z0-9]{36}`)},
	{"github_app_token", asciiToken(`ghs_[A-Za-z0-9]{36}`)},
	{"github_user_token", asciiToken(`ghu_[A-Za-z0-9]{36}`)},
	{"github_refresh", asciiToken(`ghr_[A-Za-z0-9]{36}`)},
	{"github_oauth", asciiToken(`gho_[A-Za-z0-9]{36}`)},
	{"gitlab_pat", asciiToken(`glpat-[A-Za-z0-9_-]{20,}`)},
	{"npm_token", asciiToken(`npm_[A-Za-z0-9]{30,}`)},
	{"pypi_token", asciiToken(`pypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{20,}`)},
	{"stripe_secret", asciiToken(`sk_(?:live|test)_[A-Za-z0-9]{20,}`)},
	{"stripe_restricted", asciiToken(`rk_(?:live|test)_[A-Za-z0-9]{20,}`)},
	{"square_token", asciiToken(`sq0[a-z]{3}-[A-Za-z0-9_-]{22,}`)},
	{"braintree_token", asciiToken(`access_token\$production\$[a-z0-9]{16}\$[a-f0-9]{32}`)},
	{"slack_token", asciiToken(`xox[abpr]-[0-9A-Za-z-]{10,}`)},
	{"slack_webhook", pyre.MustCompile(`https://hooks\.slack\.com/services/T[A-Za-z0-9_]{8,}/B[A-Za-z0-9_]{8,}/[A-Za-z0-9_]{20,}`)},
	{"twilio_api_key", asciiToken(`SK[0-9a-fA-F]{32}`)},
	{"twilio_account_sid", asciiToken(`AC[0-9a-fA-F]{32}`)},
	{"sendgrid_key", asciiToken(`SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`)},
	{"mailgun_key", asciiToken(`key-[A-Za-z0-9]{32}`)},
	{"discord_bot", asciiToken(`[MNO][A-Za-z0-9]{23}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27}`)},
	{"telegram_bot", asciiToken(`[0-9]{8,10}:[A-Za-z0-9_-]{35}`)},
	{"shopify_token", asciiToken(`shpat_[a-fA-F0-9]{32}`)},
	{"db_url_postgres", pyre.MustCompile(`postgres(?:ql)?://[^\s:/@]+:[^\s/@]+@[^\s]+`)},
	{"db_url_mysql", pyre.MustCompile(`mysql://[^\s:/@]+:[^\s/@]+@[^\s]+`)},
	{"db_url_mongodb", pyre.MustCompile(`mongodb(?:\+srv)?://[^\s:/@]+:[^\s/@]+@[^\s]+`)},
	{"private_key_pem", pyre.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY( BLOCK)?-----`)},
	{"jwt", asciiToken(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"credit_card", asciiToken(`(?<!\d)(?<!\d\.)(?:\d{4}[ -]?){3}\d{1,4}(?!\d)(?!\.\d)`)},
	{"ssn_us", asciiToken(`\d{3}-\d{2}-\d{4}`)},
}

var uuidPattern = asciiToken(`[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}`)

// Hit is one matched value: the label of its pattern and a fingerprint, never the value.
type Hit struct{ Detector, Preview string }

// Redaction is a screened text with every match replaced by [REDACTED:label], the labels that
// matched in first-match order, and one hit per match.
type Redaction struct {
	Content      string
	MatchedTypes []string
	Hits         []Hit
}

// fingerprint keeps the ends of value, fewer the shorter it is.
func fingerprint(value string) string {
	rs := []rune(value)
	switch n := len(rs); {
	case n < 6:
		return "[redacted]"
	case n <= 15:
		return string(rs[:2]) + "..." + string(rs[n-2:])
	default:
		return string(rs[:4]) + "..." + string(rs[n-4:])
	}
}

func digitValue(r rune) int {
	if r < utf8.RuneSelf {
		return int(r - '0')
	}
	for _, t := range unicode.Nd.R16 {
		if r >= rune(t.Lo) && r <= rune(t.Hi) {
			return int(r-rune(t.Lo)) % 10
		}
	}
	for _, t := range unicode.Nd.R32 {
		if r >= rune(t.Lo) && r <= rune(t.Hi) {
			return int(r-rune(t.Lo)) % 10
		}
	}
	return 0
}

// luhnCard reports whether a digit run with spaces or hyphens is a plausible card number: not one
// repeated digit, and a valid Luhn checksum.
func luhnCard(value string) bool {
	var digits []int
	for _, r := range value {
		if r != ' ' && r != '-' {
			digits = append(digits, digitValue(r))
		}
	}
	if !slices.ContainsFunc(digits, func(d int) bool { return d != digits[0] }) {
		return false
	}
	sum := 0
	for i, d := range digits {
		if (len(digits)-1-i)%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

// cards are the card numbers of rs: candidates that pass Luhn and are no part of a UUID. The search
// goes on one character after a rejected candidate, which may overlap a real number.
func cards(re *pyre.Regexp, rs []rune) []*pyre.Match {
	var out []*pyre.Match
	for pos := 0; ; {
		m := re.SearchRunes(rs, pos)
		if m == nil {
			return out
		}
		pos = m.Start + 1
		if !luhnCard(m.Text()) || slices.ContainsFunc(
			uuidPattern.FindIterRunes(rs, max(0, m.Start-35), min(len(rs), m.End+36)),
			func(u *pyre.Match) bool { return u.Start < m.End && u.End > m.Start }) {
			continue
		}
		out = append(out, m)
		pos = m.End
	}
}

// matched is the value a hit is made from: the whole match, or for a pattern with capture groups
// the longest of them.
func matched(m *pyre.Match) string {
	if m.NumGroups() == 0 {
		return m.Text()
	}
	best, size := "", 0
	for i := 1; i <= m.NumGroups(); i++ {
		g, _ := m.Group(i)
		if n := utf8.RuneCountInString(g); n > size {
			best, size = g, n
		}
	}
	return best
}

// ApplyRedaction replaces the secrets and personal data the patterns find in content, except those
// of the labels in exclude.
func ApplyRedaction(content string, exclude []string) Redaction {
	out := Redaction{}
	rs := []rune(content)
	for _, p := range patterns {
		if slices.Contains(exclude, p.label) {
			continue
		}
		var found []*pyre.Match
		if p.label == "credit_card" {
			found = cards(p.re, rs)
		} else {
			found = p.re.FindIterRunes(rs, 0, -1)
		}
		if len(found) == 0 {
			continue
		}
		out.MatchedTypes = append(out.MatchedTypes, p.label)
		var b strings.Builder
		last := 0
		for _, m := range found {
			if v := matched(m); v != "" {
				out.Hits = append(out.Hits, Hit{Detector: p.label, Preview: fingerprint(v)})
			}
			b.WriteString(string(rs[last:m.Start]))
			b.WriteString("[REDACTED:" + p.label + "]")
			last = m.End
		}
		b.WriteString(string(rs[last:]))
		rs = []rune(b.String())
	}
	out.Content = string(rs)
	return out
}

// Detector is the only detector this server runs; rules for others are no-ops.
const Detector = "sensitive_data"

// Decision is the screening of one item. Redacted is the text to store instead when Action is
// "redact".
type Decision struct {
	Action, Detector, Message string
	Redacted                  string
	MatchedTypes              []string
	Hits                      []Hit
}

// Screen applies the first sensitive_data rule of an enabled policy to content; nil lets it pass.
func (p Policy) Screen(content string) *Decision {
	if !p.Enabled {
		return nil
	}
	i := slices.IndexFunc(p.Rules, func(r Rule) bool { return r.On == Detector })
	if i < 0 || p.Rules[i].Action == "allow" {
		return nil
	}
	r := ApplyRedaction(content, p.Rules[i].Exclude)
	if len(r.MatchedTypes) == 0 {
		return nil
	}
	d := &Decision{Action: p.Rules[i].Action, Detector: Detector, MatchedTypes: r.MatchedTypes, Hits: r.Hits,
		Message: "Sensitive data pattern matched: " + strings.Join(r.MatchedTypes, ", ")}
	if d.Action == "redact" {
		d.Redacted = r.Content
	}
	return d
}
