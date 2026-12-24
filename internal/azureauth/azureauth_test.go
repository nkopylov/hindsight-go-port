package azureauth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

type answer struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// network answers in order; nil is no connection.
type network struct {
	t       *testing.T
	answers []*answer
	seen    []*http.Request
	forms   []url.Values
}

func (n *network) RoundTrip(r *http.Request) (*http.Response, error) {
	var form url.Values
	if r.Body != nil {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
	}
	n.seen, n.forms = append(n.seen, r), append(n.forms, form)
	if len(n.answers) == 0 {
		n.t.Fatalf("one request too many: %s", r.URL)
	}
	a := n.answers[0]
	n.answers = n.answers[1:]
	if a == nil {
		return nil, errors.New("no route")
	}
	body := regexp.MustCompile(`\n *`).ReplaceAll(a.Body, []byte(" "))
	body = bytes.ReplaceAll(bytes.ReplaceAll(body, []byte("{ "), []byte("{")), []byte(" }"), []byte("}")) // as json.dumps
	return &http.Response{StatusCode: a.Status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func setEnv(t *testing.T, env map[string]string) {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		for _, p := range []string{"AZURE_", "IDENTITY_", "MSI_", "IMDS_"} {
			if strings.HasPrefix(name, p) {
				t.Setenv(name, "")
			}
		}
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func certificate(t *testing.T) (file, thumbprint string, key *rsa.PublicKey) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	file = filepath.Join(t.TempDir(), "client.pem")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return file, base64.URLEncoding.EncodeToString(sum[:]), &k.PublicKey
}

// decode checks the signature of an assertion and gives its parts as the recorder writes them.
func decode(t *testing.T, jwt, thumbprint string, key *rsa.PublicKey) any {
	parts := strings.Split(jwt, ".")
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := rsa.VerifyPSS(key, crypto.SHA256, sum[:], signature, nil); err != nil {
		t.Error(err)
	}
	maps := make([]map[string]any, 2)
	for i := range maps {
		data, _ := base64.RawURLEncoding.DecodeString(parts[i])
		if err := json.Unmarshal(data, &maps[i]); err != nil {
			t.Fatal(err)
		}
	}
	header, claims := maps[0], maps[1]
	if header["x5t#S256"] == thumbprint {
		header["x5t#S256"] = "THUMBPRINT"
	}
	claims["life"] = claims["exp"].(float64) - claims["nbf"].(float64)
	delete(claims, "exp")
	delete(claims, "nbf")
	claims["jti"] = float64(len(claims["jti"].(string)))
	return map[string]any{"header": header, "claims": claims}
}

// TestAsAzureIdentity compares the requests and errors with those of the original's azure-identity
// (tools/goldens/azure_entra.py).
func TestAsAzureIdentity(t *testing.T) {
	type request struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		Form    map[string]any    `json:"form"`
	}
	var cases map[string]struct {
		Env      map[string]string `json:"env"`
		Answers  []*answer         `json:"answers"`
		Az       []any             `json:"az"`
		Requests []request         `json:"requests"`
		Token    string            `json:"token"`
		AzCall   string            `json:"az_call"`
		Error    *struct{ Class, Text string }
	}
	data, err := os.ReadFile("../../testdata/azureauth/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	pemFile, thumbprint, key := certificate(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			token := filepath.Join(tmp, "token")
			write := func(name, text string, mode os.FileMode) {
				if err := os.WriteFile(filepath.Join(tmp, name), []byte(text), mode); err != nil {
					t.Fatal(err)
				}
			}
			write("token", "jwt-k8s", 0o600)
			if c.Az != nil {
				write("out", c.Az[1].(string), 0o600)
				write("err", c.Az[2].(string), 0o600)
				write("az", fmt.Sprintf("#!/bin/sh\necho \"$@|$PWD|$AZURE_CORE_NO_COLOR\" > %[1]s/args\n/bin/cat %[1]s/out\n/bin/cat %[1]s/err >&2\nexit %[2]v\n", tmp, c.Az[0]), 0o700)
			}
			withCertificate := false
			for k, v := range c.Env {
				withCertificate = withCertificate || v == "PEM"
				c.Env[k] = map[string]string{"PEM": pemFile, "TOKEN": token}[v]
				if c.Env[k] == "" {
					c.Env[k] = v
				}
			}
			setEnv(t, c.Env)
			t.Setenv("PATH", tmp)
			net := &network{t: t, answers: c.Answers}
			cred := newCredential(net)
			var got string
			var err error
			for range 2 { // the second call asks nobody
				if got, err = cred.tokens.Get(t.Context()); err != nil {
					break
				}
			}
			if c.Error == nil {
				if err != nil || got != c.Token {
					t.Errorf("%q %v", got, err)
				}
			} else {
				want := strings.ReplaceAll(c.Error.Text, "TMP", tmp)
				if name == "bad-choice" { // the port has fewer sources
					want = "Invalid value for AZURE_TOKEN_CREDENTIALS: zz. Valid values are: "
					err = &Error{err.(*Error).class, err.Error()[:len(want)]}
				}
				if err == nil || err.Error() != want || llm.PyClassOf(err) != c.Error.Class {
					t.Errorf("%s: %v\nwant %s", llm.PyClassOf(err), err, want)
				}
			}
			if args, _ := os.ReadFile(filepath.Join(tmp, "args")); strings.Replace(strings.TrimSpace(string(args)), "|/usr/bin|", "|/bin|", 1) != c.AzCall { // on Linux /bin is a link
				t.Errorf("az %s\nwant %s", args, c.AzCall)
			}
			if len(net.seen) != len(c.Requests) {
				t.Fatalf("%d requests, want %d", len(net.seen), len(c.Requests))
			}
			for i, want := range c.Requests {
				r := net.seen[i]
				u, _ := url.Parse(want.URL)
				if r.Method != want.Method || r.URL.Host != u.Host || r.URL.Scheme != u.Scheme || r.URL.Path != u.Path || !reflect.DeepEqual(r.URL.Query(), u.Query()) {
					t.Errorf("%s %s, want %s", r.Method, r.URL, want.URL)
				}
				for _, h := range []string{"metadata", "x-identity-header", "content-type"} {
					if r.Header.Get(h) != want.Headers[h] {
						t.Errorf("%s: %q, want %q", h, r.Header.Get(h), want.Headers[h])
					}
				}
				var form map[string]any
				for k := range net.forms[i] {
					if form == nil {
						form = map[string]any{}
					}
					form[k] = net.forms[i].Get(k)
				}
				if withCertificate && form["client_assertion"] != nil {
					form["client_assertion"] = decode(t, form["client_assertion"].(string), thumbprint, key)
				}
				if !reflect.DeepEqual(form, want.Form) {
					t.Errorf("form %v\nwant %v", form, want.Form)
				}
			}
		})
	}
}

func TestRepeatsAndRenews(t *testing.T) {
	setEnv(t, map[string]string{"AZURE_TENANT_ID": "t", "AZURE_CLIENT_ID": "c", "AZURE_CLIENT_SECRET": "s"})
	body := func(token string, in int) *answer {
		return &answer{200, json.RawMessage(fmt.Sprintf(`{"access_token":%q,"expires_in":%d}`, token, in))}
	}
	busy := &answer{503, json.RawMessage(`{}`)}
	net := &network{t: t, answers: []*answer{busy, nil, busy, body("a", 200)}}
	c := newCredential(net)
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	get := func(want string) {
		t.Helper()
		if got, err := c.tokens.Get(t.Context()); err != nil || got != want {
			t.Errorf("%q %v, want %q", got, err, want)
		}
	}
	get("a")
	if !reflect.DeepEqual(slept, []time.Duration{firstPause, 2 * firstPause}) {
		t.Errorf("slept %v", slept)
	}
	get("a") // renewed at the earliest after the pause
	if len(net.seen) != 4 {
		t.Errorf("%d requests", len(net.seen))
	}

	at := now()
	for _, l := range []struct{ life, renew time.Duration }{{time.Hour, 55 * time.Minute}, {24 * time.Hour, 12 * time.Hour}, {time.Minute, 30 * time.Second}} {
		if got := newToken("t", at, at.Add(l.life), time.Time{}); got.Renew.Sub(at) != l.renew {
			t.Errorf("%v: renewed after %v, want %v", l.life, got.Renew.Sub(at), l.renew)
		}
	}
	if got := newToken("t", at, at.Add(time.Hour), at.Add(10*time.Minute)); got.Renew.Sub(at) != 10*time.Minute {
		t.Errorf("refresh_in: %v", got.Renew.Sub(at))
	}
}

func TestCertificateWithoutKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.pfx")
	if err := os.WriteFile(file, []byte{0x30, 0x82}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := certificateAssertion(file, "c", "a"); err == nil || err.Error() != badCertificate {
		t.Error(err)
	}
}

func TestKeyIsLeftAlone(t *testing.T) {
	if got, err := Key(t.Context(), "sk-1"); got != "sk-1" || err != nil {
		t.Error(got, err)
	}
}
