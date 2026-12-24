// Package hosted lets tests send the requests of hosted providers to a scripted server; the Python
// side is tools/pyoracle/scripted.py.
package hosted

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	tokenPath    = "/oauth2/token"
	originHeader = "X-Scripted-Origin"
)

// Redirect sends every request for another host to the server at URL.
type Redirect struct{ URL string }

func (r Redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	to, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	if req.URL.Host != to.Host {
		req = req.Clone(req.Context())
		req.Header.Set(originHeader, req.URL.Scheme+"://"+req.URL.Host)
		req.URL.Scheme, req.URL.Host, req.Host = to.Scheme, to.Host, to.Host
	}
	return http.DefaultTransport.(*http.Transport).RoundTrip(req)
}

// RedirectSignIn sends every HTTPS request of http.DefaultTransport to srv until the test ends: the
// address of Google's token endpoint is fixed for user credentials.
func RedirectSignIn(t testing.TB, srv *httptest.Server) {
	saved := http.DefaultTransport
	tr := saved.(*http.Transport).Clone()
	tr.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = saved })
}

// Origin adds the query and the host the request was made for to what the test records of it.
func Origin(r *http.Request, into map[string]any) {
	if r.URL.RawQuery != "" {
		into["query"] = r.URL.RawQuery
	}
	if o := r.Header.Get(originHeader); o != "" {
		into["origin"] = o
	}
}

// Token answers a sign-in request with "stub-token" and returns what it asked for; nil for any
// other request.
func Token(w http.ResponseWriter, r *http.Request) map[string]any {
	if r.URL.Path != tokenPath && r.URL.Path != "/token" {
		return nil
	}
	got := map[string]any{"grant_type": r.PostFormValue("grant_type")}
	if parts := strings.Split(r.PostFormValue("assertion"), "."); len(parts) == 3 {
		var claims struct{ Iss, Scope string }
		b, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(b, &claims)
		got["iss"], got["scope"] = claims.Iss, claims.Scope
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"access_token": "stub-token", "expires_in": 3600, "token_type": "Bearer"}`))
	return got
}

// Env replaces {url}, {service_account} and {adc} in the values of env.
func Env(t testing.TB, env map[string]string, serverURL string) []string {
	t.Helper()
	files := map[string]string{}
	file := func(name string, content map[string]any) string {
		if files[name] == "" {
			b, err := json.Marshal(content)
			if err != nil {
				t.Fatal(err)
			}
			files[name] = filepath.Join(t.TempDir(), name+".json")
			if err := os.WriteFile(files[name], b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return files[name]
	}
	var out []string
	for k, v := range env {
		v = strings.ReplaceAll(v, "{url}", serverURL)
		if strings.Contains(v, "{service_account}") {
			v = strings.ReplaceAll(v, "{service_account}", file("service_account", map[string]any{"type": "service_account",
				"project_id": "file-project", "private_key_id": "k1", "private_key": privateKey(t), "client_email": "svc@example.test",
				"token_uri": serverURL + tokenPath, "quota_project_id": "quota-project"}))
		}
		if strings.Contains(v, "{adc}") {
			v = strings.ReplaceAll(v, "{adc}", file("adc", map[string]any{"type": "authorized_user", "client_id": "id",
				"client_secret": "stub", "refresh_token": "stub", "quota_project_id": "quota-project"}))
		}
		out = append(out, k+"="+v)
	}
	return out
}

func privateKey(t testing.TB) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}
