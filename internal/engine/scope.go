package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Scope is what a caller's key reaches by tags. The zero value reaches everything.
type Scope struct {
	// Read are the groups every item the caller reads must satisfy, nil without a limit.
	Read []tags.Group
	// write are lists of patterns: a tag must match one of each.
	write [][]string
}

// Limited reports whether the caller's key is limited to some tags.
func (s Scope) Limited() bool { return len(s.Read) > 0 || len(s.write) > 0 }

// Reads is whether the caller may see an item with these tags.
func (s Scope) Reads(t []string) bool { return tags.SatisfyGroups(t, s.Read) }

// Writes is whether the caller may produce or change an item with these tags. An untagged item belongs to everyone,
// so a caller limited in writing may not.
func (s Scope) Writes(t []string) bool {
	return len(s.write) == 0 || len(t) > 0 && !slices.ContainsFunc(t, func(tag string) bool { return !s.writesTag(tag) })
}

func (s Scope) writesTag(tag string) bool {
	return !slices.ContainsFunc(s.write, func(patterns []string) bool {
		return !slices.ContainsFunc(patterns, func(p string) bool {
			ok, err := obscopes.FnmatchCase(tag, p)
			return ok && err == nil
		})
	})
}

// Unwritable are the tags of t outside the caller's rights, sorted and joined for an error text.
func (s Scope) Unwritable(t []string) string {
	var out []string
	for _, tag := range t {
		if !s.writesTag(tag) {
			out = append(out, tag)
		}
	}
	if out == nil {
		return "(untagged)"
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// CheckWrite is a 403 when the caller may not write an item with these tags; what names the item.
func (s Scope) CheckWrite(t []string, what string) error {
	if s.Writes(t) {
		return nil
	}
	return &ErrValidation{Status: 403, Reason: fmt.Sprintf("You can't write %s tagged %s", what, s.Unwritable(t))}
}

// Scoped is Authenticate for an operation that applies the caller's rights by tags itself. The operation validator is
// asked about op on the bank.
func (e *Engine) Scoped(ctx context.Context, rc *RequestContext, bank string, op Op) (context.Context, Scope, error) {
	ctx, err := e.authenticate(ctx, rc)
	if err != nil {
		return ctx, Scope{}, err
	}
	if err := e.askBank(ctx, rc, bank, op); err != nil {
		return ctx, Scope{}, err
	}
	s, err := e.scope(ctx, rc, bank)
	return ctx, s, err
}

func (e *Engine) scope(ctx context.Context, rc *RequestContext, bank string) (Scope, error) {
	var s Scope
	if ctx.Value(unscopedKey{}) != nil {
		return s, nil
	}
	if !rc.Internal && rc.caller != nil && rc.caller.Rights != nil {
		s = Scope{Read: rc.caller.Rights.Read, write: [][]string{rc.caller.Rights.Write}}
	}
	return e.validatorScope(ctx, rc, bank, s)
}

// scopeFirst are the operations whose rights by tags are checked before the validator is asked, as Hindsight does.
var scopeFirst = map[Op]bool{plugin.DeleteBank: true, plugin.UpdateBankConfig: true, plugin.ResetBankConfig: true,
	plugin.ClearObservations: true, plugin.RetryFailedConsolidation: true}

// BankWide is Authenticate for an operation on a whole bank, which a caller limited to some tags may not run; what
// completes "can't".
func (e *Engine) BankWide(ctx context.Context, rc *RequestContext, what, bank string, op Op) (context.Context, error) {
	later := scopeFirst[op]
	first := op
	if later {
		first = OwnHook
	}
	ctx, s, err := e.Scoped(ctx, rc, bank, first)
	if err == nil && s.Limited() {
		err = &ErrValidation{Status: 403, Reason: "A tag-scoped caller can't " + what}
	}
	if err == nil && later {
		err = e.askBank(ctx, rc, bank, op)
	}
	return ctx, err
}

// Narrow is groups with the caller's own added: a request narrows what a key reads and never widens it.
func (s Scope) Narrow(groups []tags.Group) []tags.Group {
	if len(s.Read) == 0 {
		return groups
	}
	return append(slices.Clone(groups), s.Read...)
}
