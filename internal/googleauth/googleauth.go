// Package googleauth signs requests to Google Cloud: with a service account key file, or with
// Application Default Credentials.
package googleauth

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const scope = "https://www.googleapis.com/auth/cloud-platform"

// Credentials hands out access tokens, renewed before they expire.
type Credentials struct {
	source oauth2.TokenSource
	// QuotaProject is the project that pays for the requests; "" is the one the credentials belong to.
	QuotaProject string
}

// Error is a failed sign-in.
type Error struct{ Err error }

func (e *Error) Error() string   { return "Google sign-in: " + e.Err.Error() }
func (e *Error) Unwrap() error   { return e.Err }
func (e *Error) PyClass() string { return "RefreshError" }

// Load reads the service account key file, or finds the Application Default Credentials when
// keyFile is "".
func Load(ctx context.Context, keyFile string) (*Credentials, error) {
	ctx = context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, &http.Client{Timeout: time.Minute})
	if keyFile != "" {
		data, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, &Error{Err: err}
		}
		c, err := google.CredentialsFromJSONWithType(ctx, data, google.ServiceAccount, scope)
		if err != nil {
			return nil, &Error{Err: err}
		}
		return &Credentials{source: c.TokenSource}, nil
	}
	c, err := google.FindDefaultCredentials(ctx, scope)
	if err != nil {
		return nil, &Error{Err: err}
	}
	quota := os.Getenv("GOOGLE_CLOUD_QUOTA_PROJECT")
	if quota == "" && c.JSON != nil {
		var f struct {
			Type         string `json:"type"`
			QuotaProject string `json:"quota_project_id"`
		}
		if json.Unmarshal(c.JSON, &f) == nil && f.Type != string(google.ServiceAccount) {
			quota = f.QuotaProject
		}
	}
	return &Credentials{source: c.TokenSource, QuotaProject: quota}, nil
}

// Header is the Authorization header of one request.
func (c *Credentials) Header() (http.Header, error) {
	t, err := c.source.Token()
	if err != nil {
		return nil, &Error{Err: err}
	}
	return http.Header{"Authorization": {"Bearer " + t.AccessToken}}, nil
}
