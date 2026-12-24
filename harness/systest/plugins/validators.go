// Package systest has the extensions of Hindsight's own system tests (server_extensions/) as plugins, under the
// Python names, so that the tests run against this server unchanged.
package systest

import (
	"context"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/plugin"
)

func init() {
	register := func(name string, v plugin.OperationValidator) {
		plugin.RegisterOperationValidator(name, func(plugin.Settings) (plugin.OperationValidator, error) { return v, nil })
	}
	register("tag_scope_validator:UserTagScope", userTagScope{})
	register("publication_rules_validator:PublicationRules", publicationRules{})
	register("memory_review_validator:MemoryReviewer", memoryReviewer{})
}

// userTagScope confines a key to its own tag and the shared rules, and a key "bank:<id>" to one bank.
type userTagScope struct{ plugin.AllowAll }

const bankKey = "bank:"

func tagUser(by plugin.Actor) string {
	if strings.HasPrefix(by.APIKey, bankKey) {
		return ""
	}
	return by.APIKey
}

func (userTagScope) ValidateBankWrite(_ context.Context, r *plugin.BankWriteRequest) error {
	if bank, ok := strings.CutPrefix(r.By.APIKey, bankKey); ok && bank != r.Bank {
		return plugin.Reject("key may not write to bank " + r.Bank)
	}
	return nil
}

func (userTagScope) ValidateImport(_ context.Context, r *plugin.ImportRequest) error {
	if slices.ContainsFunc(r.Documents, func(d plugin.ImportDocument) bool { return strings.Contains(d.Content, "OVER-QUOTA") }) {
		return &plugin.Rejection{Reason: "import exceeds the quota", Status: 402}
	}
	return nil
}

func (userTagScope) ReadScope(_ context.Context, by plugin.Actor, _ string) ([]plugin.TagGroup, error) {
	if user := tagUser(by); user != "" {
		return []plugin.TagGroup{plugin.AnyOf("user:"+user, "kind:rule")}, nil
	}
	return nil, nil
}

func (userTagScope) WriteScope(_ context.Context, by plugin.Actor, _ string) ([]string, error) {
	switch user := tagUser(by); user {
	case "":
		return nil, nil
	case "kate":
		return []string{"user:kate", "kind:rule"}, nil
	default:
		return []string{"user:" + user}, nil
	}
}

// publicationRules never publishes a page with a word; a page named Redraft… gets another draft instead.
type publicationRules struct{ plugin.AllowAll }

func (publicationRules) ValidateMentalModelCandidate(_ context.Context, r *plugin.MentalModelCandidate) error {
	if strings.Contains(r.Content, "UNPUBLISHABLE") {
		return &plugin.Rejection{Reason: "the page must not contain the word UNPUBLISHABLE", Retry: strings.HasPrefix(r.Name, "Redraft")}
	}
	return nil
}

// memoryReviewer drops what mentions a password and tags the rest.
type memoryReviewer struct{ plugin.AllowAll }

func review(text string, tags []string, tag string) plugin.Review {
	if strings.Contains(strings.ToLower(text), "password") {
		return plugin.Review{Drop: true}
	}
	return plugin.Review{Tags: append(slices.Clone(tags), tag)}
}

func (memoryReviewer) FilterRetainFacts(_ context.Context, r *plugin.RetainFacts) ([]plugin.Review, error) {
	out := make([]plugin.Review, len(r.Facts))
	for i, f := range r.Facts {
		out[i] = review(f.Text, f.Tags, "reviewed")
	}
	return out, nil
}

func (memoryReviewer) FilterConsolidationActions(_ context.Context, r *plugin.ConsolidationActions) ([]plugin.Review, error) {
	out := make([]plugin.Review, len(r.Actions))
	for i, a := range r.Actions {
		out[i] = review(a.Text, a.Tags, "reviewed:observation")
	}
	return out, nil
}
