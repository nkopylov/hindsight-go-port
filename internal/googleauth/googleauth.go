// Package googleauth signs requests to Google Cloud: with a service account key file, or with
// Application Default Credentials.
package googleauth

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const scope = "https://www.googleapis.com/auth/cloud-platform"

// Credentials hands out access tokens, renewed before they expire.
type Credentials struct {
	source oauth2.TokenSource
	// QuotaProject is the project that pays for the requests; "" is the one the credentials belong to.
	QuotaProject string
	file         []byte // nil on a machine of Google Cloud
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
		return &Credentials{source: c.TokenSource, file: data}, nil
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
	return &Credentials{source: c.TokenSource, QuotaProject: quota, file: c.JSON}, nil
}

// Header is the Authorization header of one request.
func (c *Credentials) Header() (http.Header, error) {
	t, err := c.source.Token()
	if err != nil {
		return nil, &Error{Err: err}
	}
	return http.Header{"Authorization": {"Bearer " + t.AccessToken}}, nil
}

// ServiceAccount signs requests with the key itself, without asking Google for a token. data is the key file.
func ServiceAccount(data []byte) (*Credentials, error) {
	source, err := google.JWTAccessTokenSourceWithScope(data, scope)
	if err != nil {
		return nil, &Error{Err: err}
	}
	c := &Credentials{source: source, file: data}
	_, err = c.key()
	return c, err
}

// key is the private key in the credentials file, nil without one.
func (c *Credentials) key() (*rsa.PrivateKey, error) {
	var f struct {
		PrivateKey string `json:"private_key"`
	}
	if json.Unmarshal(c.file, &f) != nil || f.PrivateKey == "" {
		return nil, nil
	}
	block, _ := pem.Decode([]byte(f.PrivateKey))
	if block == nil {
		return nil, &Error{Err: errors.New("the private key is not in PEM format")}
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, &Error{Err: err}
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, &Error{Err: errors.New("the private key is not an RSA key")}
	}
	return key, nil
}

// Email is the service account the credentials stand for: that of the credentials file or of this machine.
func (c *Credentials) Email() (string, error) {
	var f struct {
		Email       string `json:"client_email"`
		Impersonate string `json:"service_account_impersonation_url"`
	}
	if c.file != nil && json.Unmarshal(c.file, &f) == nil {
		_, account, _ := strings.Cut(f.Impersonate, "/serviceAccounts/")
		account, _, _ = strings.Cut(account, ":")
		if email := cmp.Or(f.Email, account); email != "" {
			return email, nil
		}
		return "", &Error{Err: errors.New("the credentials belong to no service account")}
	}
	email, err := metadata.NewClient(&http.Client{Timeout: 10 * time.Second}).Email("")
	if err != nil {
		return "", &Error{Err: err}
	}
	return strings.TrimSpace(email), nil
}

var iamURL = "https://iamcredentials.googleapis.com"

// Sign is the RSA-SHA256 signature of the service account email under data, made with the key in the credentials file or
// by Google's IAM service, which asks for the role Service Account Token Creator.
func (c *Credentials) Sign(ctx context.Context, email string, data []byte) ([]byte, error) {
	key, err := c.key()
	if err != nil {
		return nil, err
	}
	if key != nil {
		sum := sha256.Sum256(data)
		return rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	}
	h, err := c.Header()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string][]byte{"payload": data})
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, iamURL+"/v1/projects/-/serviceAccounts/"+url.PathEscape(email)+":signBlob",
		bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header = h
	r.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: time.Minute}).Do(r)
	if err != nil {
		return nil, &Error{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &Error{Err: err}
	}
	var signed struct {
		SignedBlob []byte `json:"signedBlob"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Err: fmt.Errorf("signBlob for %s: %s: %s", email, resp.Status, answer)}
	}
	if err := json.Unmarshal(answer, &signed); err != nil {
		return nil, &Error{Err: err}
	}
	return signed.SignedBlob, nil
}
