package googleauth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestServiceAccountKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range []*pem.Block{{Type: "PRIVATE KEY", Bytes: der}, {Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}} {
		file, err := json.Marshal(map[string]string{"type": "service_account", "client_email": "a@b.c", "private_key_id": "kid", "private_key": string(pem.EncodeToMemory(block))})
		if err != nil {
			t.Fatal(err)
		}
		c, err := ServiceAccount(file)
		if err != nil {
			t.Fatal(err)
		}
		if h, err := c.Header(); err != nil || strings.Count(h.Get("Authorization"), ".") != 2 {
			t.Errorf("not a signed token: %v", err)
		}
		email, err := c.Email()
		if err != nil || email != "a@b.c" {
			t.Errorf("Email = %q, %v", email, err)
		}
		signature, err := c.Sign(t.Context(), email, []byte("data"))
		sum := sha256.Sum256([]byte("data"))
		if err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], signature) != nil {
			t.Errorf("Sign: %v", err)
		}
	}
	for _, bad := range []string{"", "{}", `{"type":"service_account","client_email":"a","private_key":"x"}`} {
		if _, err := ServiceAccount([]byte(bad)); err == nil {
			t.Errorf("%q is taken for a key", bad)
		}
	}
}

func TestSignWithIAM(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/email" {
			_, _ = io.WriteString(w, "vm@b.c")
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/vm@b.c:signBlob" || string(body) != `{"payload":"ZGF0YQ=="}` || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s %s", r.Method, r.URL, body)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"keyId":"k","signedBlob":"c2lnbmVk"}`)
	}))
	defer srv.Close()
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL, "http://"))
	old := iamURL
	iamURL = srv.URL
	defer func() { iamURL = old }()

	c := &Credentials{source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok"})}
	email, err := c.Email()
	if err != nil || email != "vm@b.c" {
		t.Fatalf("Email = %q, %v", email, err)
	}
	if got, err := c.Sign(t.Context(), email, []byte("data")); err != nil || string(got) != "signed" {
		t.Errorf("Sign = %q, %v", got, err)
	}
	status = http.StatusForbidden
	if _, err := c.Sign(t.Context(), email, []byte("data")); err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
		t.Errorf("refused: %v", err)
	}
	c.file = []byte(`{"type":"external_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/i@b.c:generateAccessToken"}`)
	if email, err := c.Email(); err != nil || email != "i@b.c" {
		t.Errorf("impersonated: %q, %v", email, err)
	}
	c.file = []byte(`{"type":"authorized_user"}`)
	if email, err := c.Email(); err == nil {
		t.Errorf("a person is the service account %q", email)
	}
}
