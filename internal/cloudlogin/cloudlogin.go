// Package cloudlogin signs in to Hindsight Cloud and stores the API key that the "hindsight" providers use
// (cloudkey.OrSaved reads it).
package cloudlogin

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	cloudURL       = "https://ui.hindsight.ai"
	keyPrefix      = "hsk_"
	credentialFile = "credentials.json"
	loginTimeout   = 10 * time.Minute
	pagePolicy     = "default-src 'none'; style-src 'unsafe-inline'; img-src data:"
)

//go:embed callback.html
var callbackHTML string

func callbackPage(q url.Values) string {
	heading := "Signed in to Hindsight Cloud"
	if org := q.Get("org_name"); org != "" {
		heading = "Signed in to " + html.EscapeString(org)
	}
	return strings.NewReplacer("{heading}", heading, "{body}", "Your API key is saved. Return to the terminal.").Replace(callbackHTML)
}

// credential is the content of credentials.json.
type credential struct{ apiKey, orgID, orgName, cloudURL, createdAt string }

func read(path string) (c credential, ok bool) {
	m := oauthstore.Read(path)
	key, ok := oauthstore.Get(m, "api_key").(string)
	return credential{apiKey: key, orgID: oauthstore.Str(m, "org_id"), orgName: oauthstore.Str(m, "org_name"),
		cloudURL: cmp.Or(oauthstore.Str(m, "cloud_url"), cloudURL), createdAt: oauthstore.Str(m, "created_at")}, ok
}

// CLI runs the commands of `hindsight-admin cloud` on the login in Home.
type CLI struct {
	Home  string
	Clock clock.Clock
	// Say prints a line for the user. OpenBrowser reports whether it opened the link.
	Say         func(string)
	OpenBrowser func(string) bool
}

func (c *CLI) path() string { return filepath.Join(c.Home, credentialFile) }

func (c *CLI) write(ctx context.Context, cred credential) error {
	out := pyjson.NewOrderedMap()
	for _, f := range [][2]string{{"api_key", cred.apiKey}, {"org_id", cred.orgID}, {"org_name", cred.orgName}, {"cloud_url", cred.cloudURL},
		{"created_at", cred.createdAt}} {
		out.Set(f[0], nil)
		if f[1] != "" {
			out.Set(f[0], f[1])
		}
	}
	text, err := pyjson.Dumps(out, pyjson.Options{Indent: pyjson.Spaces(2)})
	if err != nil {
		return err
	}
	release, err := oauthstore.Lock(ctx, c.path(), 30*time.Second, "hindsight cloud credential store")
	if err != nil {
		return err
	}
	defer release()
	return oauthstore.WritePrivate(c.path(), text+"\n")
}

// Login waits for the browser to bring the key that the user approved, on port or on a free one for 0.
func (c *CLI) Login(ctx context.Context, port int) error {
	c.Say("  This signs you in to Hindsight Cloud and saves an API key for\n" +
		"  the hindsight decision model. It is billed to your organization's credits.\n")
	state := oauthstore.Random(32)
	listener, err := oauthstore.Listen(port, "/callback", state, pagePolicy, callbackPage)
	if err != nil {
		return fmt.Errorf("Cannot open 127.0.0.1:%d for the sign-in callback (%w); try --port.", port, err) //nolint:staticcheck // Hindsight's text
	}
	host, _ := os.Hostname()
	link := fmt.Sprintf("%s/connect/desktop?port=%d&state=%s&source=hindsight_cli&host=%s", cloudURL, listener.Port, state, url.QueryEscape(host))
	if c.OpenBrowser != nil && c.OpenBrowser(link) {
		c.Say("  · Opened your browser to sign in.")
		c.Say("  Browser didn't open? Use this link:\n\n  " + link + "\n")
	} else {
		c.Say("Open this link in a browser on this machine to sign in:\n\n" + link + "\n")
	}
	q, ok := listener.Wait(ctx, loginTimeout)
	if !ok {
		return errors.New("Timed out waiting for the browser sign-in.") //nolint:staticcheck // Hindsight's text
	}
	cred := credential{apiKey: q.Get("key"), orgID: q.Get("org_id"), orgName: q.Get("org_name"), cloudURL: cloudURL,
		createdAt: strings.Replace(pyfmt.Isoformat(c.Clock.Now().UTC().Truncate(time.Second)), "+00:00", "Z", 1)}
	if !strings.HasPrefix(cred.apiKey, keyPrefix) {
		return errors.New("Hindsight Cloud returned no API key.") //nolint:staticcheck // Hindsight's text
	}
	if err := c.write(ctx, cred); err != nil {
		return err
	}
	c.Say(fmt.Sprintf(`  ✓ Signed in to %[1]s

  Your API key:

  %[2]s

  Saved to %[3]s (only you can read it).
  Keep it secret. Revoke it any time at %[4]s/api-keys

  Add these to your Hindsight .env, then restart Hindsight:

    HINDSIGHT_API_DECISION_MODEL_PROVIDER=hindsight
    HINDSIGHT_API_DECISION_MODEL_API_KEY=%[2]s

  Optionally, embeddings and reranking on Hindsight Inference too:

    HINDSIGHT_API_EMBEDDINGS_PROVIDER=hindsight
    HINDSIGHT_API_EMBEDDINGS_HINDSIGHT_API_KEY=%[2]s
    HINDSIGHT_API_RERANKER_PROVIDER=hindsight
    HINDSIGHT_API_RERANKER_HINDSIGHT_API_KEY=%[2]s`,
		cmp.Or(cred.orgName, cred.orgID, "Hindsight Cloud"), cred.apiKey, c.path(), cred.cloudURL))
	return nil
}

// Import copies a credentials.json made on a machine with a browser.
func (c *CLI) Import(ctx context.Context, source string) error {
	cred, ok := read(source)
	if !ok {
		return fmt.Errorf("%s is not a Hindsight Cloud credentials file.", source) //nolint:staticcheck // Hindsight's text
	}
	if err := c.write(ctx, cred); err != nil {
		return err
	}
	c.Say("Saved " + c.path() + ".")
	return nil
}

// Status describes the login with the last characters of its key.
func (c *CLI) Status() {
	cred, ok := read(c.path())
	if !ok {
		c.Say("Not signed in (no " + c.path() + "). Run `hindsight-admin cloud login`.")
		return
	}
	c.Say("Credential file: " + c.path())
	c.Say("Organization: " + cmp.Or(cred.orgName, "(unknown)") + " (" + cmp.Or(cred.orgID, "?") + ")")
	c.Say("Key: " + keyPrefix + "…" + cred.apiKey[max(0, len(cred.apiKey)-4):])
	c.Say("Cloud: " + cred.cloudURL)
	c.Say("Signed in: " + cmp.Or(strings.Replace(cred.createdAt, "Z", "+00:00", 1), "(unknown)"))
}

// Logout deletes the stored key.
func (c *CLI) Logout() error {
	if err := os.Remove(c.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c.Say("Signed out; removed " + c.path() + ". The key stays valid until you revoke it under API Keys.")
	return nil
}
