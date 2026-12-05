// Package memorydefense holds the bank's memory_defense policy: parsing and validating the
// configured value.
package memorydefense

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Actions a rule can take, sorted.
var Actions = []string{"allow", "block", "redact"}

// RedactionLabels are the labels of the regex redaction patterns, sorted.
var RedactionLabels = []string{
	"anthropic_key", "aws_access_key", "aws_secret_key", "aws_session_token", "braintree_token",
	"credit_card", "databricks_token", "db_url_mongodb", "db_url_mysql", "db_url_postgres",
	"digitalocean_token", "discord_bot", "github_app_token", "github_fg_pat", "github_oauth",
	"github_refresh", "github_token", "github_user_token", "gitlab_pat", "google_api_key",
	"google_oauth_token", "groq_key", "hindsight_key", "huggingface_token", "jwt", "mailgun_key",
	"npm_token", "openai_admin_key", "openai_key", "openai_project_key", "perplexity_key",
	"private_key_pem", "pypi_token", "replicate_token", "sendgrid_key", "shopify_token",
	"slack_token", "slack_webhook", "square_token", "ssn_us", "stripe_restricted", "stripe_secret",
	"telegram_bot", "twilio_account_sid", "twilio_api_key", "xai_key",
}

// Rule screens items with detector On.
type Rule struct {
	On      string
	Action  string
	Exclude []string // pattern labels skipped, sorted, unique
}

// Policy is a parsed memory_defense value.
type Policy struct {
	Enabled bool
	Rules   []Rule
}

// ParsePolicy parses a bank's memory_defense value (a JSON-decoded value, nil for unset). An
// invalid policy is a ValueError; a value of the wrong shape raises the AttributeError or
// TypeError Python would.
func ParsePolicy(raw any) (Policy, error) {
	if raw == nil {
		return Policy{}, nil
	}
	rulesRaw, err := pyval.Get(raw, "rules", []any{})
	if err != nil {
		return Policy{}, err
	}
	if !pyval.Truthy(rulesRaw) {
		rulesRaw = []any{}
	}
	items, err := pyval.Iter(rulesRaw)
	if err != nil {
		return Policy{}, err
	}
	var rules []Rule
	for _, item := range items {
		onRaw, err := pyval.Get(item, "on", nil)
		if err != nil {
			return Policy{}, err
		}
		on, ok := onRaw.(string)
		if !ok || on == "" {
			return Policy{}, pyval.ValueError("invalid on " + pyval.Repr(onRaw) + "; must be a non-empty string")
		}
		actionRaw, _ := pyval.Get(item, "action", nil)
		if err := pyval.Hashable(actionRaw); err != nil {
			return Policy{}, err
		}
		action, ok := actionRaw.(string)
		if !ok || !slices.Contains(Actions, action) {
			return Policy{}, pyval.ValueError("invalid action " + pyval.Repr(actionRaw) + "; must be one of " + pyval.ReprStrings(Actions))
		}
		excludeRaw, _ := pyval.Get(item, "exclude", nil)
		if !pyval.Truthy(excludeRaw) {
			excludeRaw = []any{}
		}
		exclude, ok := strings(excludeRaw)
		if !ok {
			return Policy{}, pyval.ValueError("invalid exclude " + pyval.Repr(excludeRaw) + "; must be a list of pattern labels")
		}
		slices.Sort(exclude)
		exclude = slices.Compact(exclude)
		if on == "sensitive_data" {
			var unknown []string
			for _, l := range exclude {
				if _, found := slices.BinarySearch(RedactionLabels, l); !found {
					unknown = append(unknown, l)
				}
			}
			if len(unknown) > 0 {
				return Policy{}, pyval.ValueError("unknown exclude pattern(s) " + pyval.ReprStrings(unknown) + "; must be one of " + pyval.ReprStrings(RedactionLabels))
			}
		}
		rules = append(rules, Rule{On: on, Action: action, Exclude: exclude})
	}
	enabled, _ := pyval.Get(raw, "enabled", false)
	return Policy{Enabled: pyval.Truthy(enabled), Rules: rules}, nil
}

func strings(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}
