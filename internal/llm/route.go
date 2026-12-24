package llm

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Router decides how a call about to go to p is sent: by another provider (nil: p), with other credentials (nil:
// its own). An error refuses the call.
type Router func(ctx context.Context, p *Provider) (*Provider, *Credentials, error)

// Credentials replace the key of one call and add headers to it. Neither may be logged.
type Credentials struct {
	APIKey  *string
	Headers [][2]string
}

// CredentialTaker is an implementation that sends a call with the Credentials of its context. HeaderNames are the
// configured headers, which it sends after its own key.
type CredentialTaker interface {
	TakesCredentials() bool
	HeaderNames() []string
}

type credentialsKey struct{}

// Apply sets the credentials bound to the request's context.
func Apply(r *http.Request) {
	c, _ := r.Context().Value(credentialsKey{}).(*Credentials)
	if c == nil {
		return
	}
	if c.APIKey != nil {
		r.Header.Set("Authorization", "Bearer "+*c.APIKey)
	}
	for _, h := range c.Headers {
		r.Header.Set(h[0], h[1])
	}
}

func (p *Provider) route(ctx context.Context) (context.Context, *Provider, error) {
	if p.Router == nil {
		return ctx, p, nil
	}
	other, creds, err := p.Router(ctx, p)
	if err != nil {
		return ctx, nil, err
	}
	if other != nil {
		p = other
	}
	if creds != nil && (creds.APIKey != nil || len(creds.Headers) > 0) {
		if err := p.checkCredentials(ctx, creds); err != nil {
			return ctx, nil, err
		}
	}
	return context.WithValue(ctx, credentialsKey{}, creds), p, nil
}

// checkCredentials refuses a call that would go out on the server's own account in spite of creds.
func (p *Provider) checkCredentials(ctx context.Context, creds *Credentials) error {
	bank := "None"
	if id := CallBank(ctx); id != nil {
		bank, _ = pyfmt.Repr(*id)
	}
	t, ok := p.Impl.(CredentialTaker)
	if !ok || !t.TakesCredentials() {
		return &config.LLMRefusedError{Msg: fmt.Sprintf("The LLM request extension chose credentials for bank %s, but provider '%s' "+
			"cannot send a call with per-request credentials. Refusing rather than sending it on its configured credentials.", bank, p.Name)}
	}
	if creds.APIKey == nil {
		return nil
	}
	var clashing []string
	for _, name := range t.HeaderNames() {
		lower := strings.ToLower(name)
		secret := slices.ContainsFunc([]string{"auth", "key", "token", "secret", "cookie"}, func(h string) bool { return strings.Contains(lower, h) })
		replaced := slices.ContainsFunc(creds.Headers, func(h [2]string) bool { return strings.EqualFold(h[0], name) })
		if secret && !replaced {
			quoted, _ := pyfmt.Repr(name)
			clashing = append(clashing, quoted)
		}
	}
	if len(clashing) > 0 {
		return &config.LLMRefusedError{Msg: fmt.Sprintf("The LLM request extension chose a key for bank %s, but the LLM's default headers "+
			"[%s] carry a credential that would override it. Refusing rather than sending the call on those; override the header in "+
			"the answer's headers, or drop it from the defaults.", bank, strings.Join(clashing, ", "))}
	}
	return nil
}

// CallBank is the bank a call is made for: that of the operation run, else the one bound by WithBankID.
func CallBank(ctx context.Context) *string {
	if tc := TraceContextFrom(ctx); tc != nil && tc.BankID != nil && *tc.BankID != "" {
		return tc.BankID
	}
	return BankIDFrom(ctx)
}
