// Package azureauth signs in to Azure OpenAI with Microsoft Entra ID, where an API key is "azure-entra".
// It looks for an identity as azure-identity's DefaultAzureCredential does.
package azureauth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/tokencache"
)

// APIKey in place of a key asks for the sign-in.
const APIKey = "azure-entra"

const (
	resource = "https://cognitiveservices.azure.com"

	renewBefore  = 5 * time.Minute
	renewPause   = 30 * time.Second
	halfLifeFrom = 2 * time.Hour // a token that lives longer is renewed at half its life

	troubleshoot = "\nTo mitigate this issue, please refer to the troubleshooting guidelines here at " +
		"https://aka.ms/azsdk/python/identity/defaultazurecredential/troubleshoot."
)

// Error is a failed sign-in.
type Error struct{ class, msg string }

func (e *Error) Error() string   { return e.msg }
func (e *Error) PyClass() string { return e.class }

// unavailable says that a source has no identity here, so the next one is asked.
type unavailable string

func (e unavailable) Error() string { return string(e) }

type source struct {
	name  string
	fetch func(*Credential, context.Context) (tokencache.Token, error)
}

var (
	environment     = source{"EnvironmentCredential", (*Credential).environment}
	workload        = source{"WorkloadIdentityCredential", (*Credential).workload}
	managedIdentity = source{"ManagedIdentityCredential", (*Credential).managedIdentity}
	azureCLI        = source{"AzureCliCredential", (*Credential).azureCLI}

	choices = map[string][]source{
		"":                            {environment, workload, managedIdentity, azureCLI},
		"dev":                         {azureCLI},
		"prod":                        {environment, workload, managedIdentity},
		"azureclicredential":          {azureCLI},
		"environmentcredential":       {environment},
		"managedidentitycredential":   {managedIdentity},
		"workloadidentitycredential":  {workload},
		"azuredeveloperclicredential": nil,
		"azurepowershellcredential":   nil,
		"visualstudiocodecredential":  nil,
	}
)

// Credential finds an identity in the environment and keeps its token.
type Credential struct {
	transport http.RoundTripper // nil: the network
	sleep     func(context.Context, time.Duration) error
	tokens    tokencache.Cache
	found     *source // the source that gave a token; only fetch uses it, once at a time
	imds      bool    // the metadata service has answered
}

func newCredential(transport http.RoundTripper) *Credential {
	c := &Credential{transport: transport, sleep: sleep}
	c.tokens.Fetch, c.tokens.Pause = c.fetch, renewPause
	return c
}

var shared = sync.OnceValue(func() *Credential { return newCredential(nil) })

// Key is what goes into the Authorization header for a configured key: the key, or a token for "azure-entra".
func Key(ctx context.Context, key string) (string, error) {
	if key != APIKey {
		return key, nil
	}
	return shared().tokens.Get(ctx)
}

func choice() string { return strings.ToLower(strings.TrimSpace(os.Getenv("AZURE_TOKEN_CREDENTIALS"))) }

func (c *Credential) fetch(ctx context.Context) (tokencache.Token, error) {
	if c.found != nil {
		return c.found.fetch(c, ctx)
	}
	sources, ok := choices[choice()]
	if len(sources) == 0 {
		var valid []string
		for name, sources := range choices {
			if !ok || len(sources) > 0 {
				valid = append(valid, name)
			}
		}
		slices.Sort(valid)
		valid = slices.DeleteFunc(valid, func(s string) bool { return s == "" || s == "dev" || s == "prod" })
		list := " Valid values are: " + strings.Join(append([]string{"dev", "prod"}, valid...), ", ") + "."
		if ok {
			return tokencache.Token{}, &Error{"ValueError", "AZURE_TOKEN_CREDENTIALS=" + choice() + " is not supported by the Go server." + list}
		}
		return tokencache.Token{}, &Error{"ValueError", "Invalid value for AZURE_TOKEN_CREDENTIALS: " + choice() + "." + list}
	}
	var attempts strings.Builder
	for _, s := range sources {
		token, err := s.fetch(c, ctx)
		if err == nil {
			c.found = &s
			return token, nil
		}
		attempts.WriteString("\n\t" + s.name + ": " + err.Error())
		var none unavailable
		if !errors.As(err, &none) {
			break
		}
	}
	return tokencache.Token{}, &Error{"ClientAuthenticationError",
		"DefaultAzureCredential failed to retrieve a token from the included credentials.\nAttempted credentials:" + attempts.String() + troubleshoot}
}

// newToken is a token of the time now; renew is when its issuer wants it renewed, or zero.
func newToken(value string, now, expires, renew time.Time) tokencache.Token {
	if life := expires.Sub(now); renew.IsZero() && life >= halfLifeFrom {
		renew = now.Add(life / 2)
	}
	if early := expires.Add(-renewBefore); renew.IsZero() || early.Before(renew) {
		renew = early
	}
	if pause := now.Add(renewPause); renew.Before(pause) {
		renew = pause
	}
	return tokencache.Token{Value: value, Renew: renew, Expires: expires}
}

func now() time.Time { return clock.Real{}.Now() }

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
