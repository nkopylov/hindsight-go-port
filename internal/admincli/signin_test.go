package admincli

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var updateSignIn = flag.Bool("update-signin", false, "record testdata/llm/signin.json from the reference (.venv-ref)")

const signInGolden = "../../testdata/llm/signin.json"

const (
	planScopes = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	xaiServer  = "https://auth.x.ai/oauth2/"
	openai     = "https://auth.openai.com/"
)

// issuer is the user's browser and the authorization servers of OpenAI, xAI and Hindsight Cloud.
type issuer struct {
	t   *testing.T
	url string
	key *rsa.PrivateKey

	// callback changes the parameters the browser comes back with, claims those of the ID token; answers replace the
	// server's, in order, by URL.
	callback map[string]string
	claims   map[string]any
	scope    string
	answers  map[string][]string

	mu       sync.Mutex
	nonce    string
	browser  []any
	requests []any
	visits   sync.WaitGroup
}

func (s *issuer) record(events *[]any, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*events = append(*events, v)
}

func segment(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *issuer) idToken(audience string) string {
	now := clock.Real{}.Now().Unix()
	claims := map[string]any{"iss": "https://auth.openai.com", "aud": audience, "sub": "user-1", "email": "a@example.com", "nonce": s.nonce,
		"iat": now, "exp": now + 600}
	maps.Copy(claims, s.claims)
	text := segment(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + segment(claims)
	sum := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		s.t.Error(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// visit is what the user does with a link: a stray request reaches the callback first.
func (s *issuer) visit(link string) {
	defer s.visits.Done()
	u, err := url.Parse(link)
	if err != nil {
		s.t.Error(err)
		return
	}
	q := u.Query()
	s.record(&s.browser, link)
	s.mu.Lock()
	s.nonce = q.Get("nonce")
	s.mu.Unlock()
	target, params := q.Get("redirect_uri"), map[string]string{"code": "code-1", "state": q.Get("state"), "client_id": "oaiapp_1"}
	if target == "" {
		target = "http://127.0.0.1:" + q.Get("port") + "/callback"
		params = map[string]string{"state": q.Get("state"), "key": "hsk_new_key_abcd", "org_id": "org-a", "org_name": "<b>Acme</b>"}
	}
	maps.Copy(params, s.callback)
	for _, state := range []string{"forged", params["state"]} {
		v := url.Values{}
		for k, p := range params {
			v.Set(k, p)
		}
		v.Set("state", state)
		resp, err := http.Get(target + "?" + v.Encode())
		if err != nil {
			s.t.Error(err)
			return
		}
		page, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		headers := map[string]string{}
		for _, k := range []string{"Content-Type", "Content-Security-Policy", "Referrer-Policy", "Cache-Control"} {
			headers[k] = resp.Header.Get(k)
		}
		// The cloud page of the port has no logo.
		text := regexp.MustCompile(`(?s)\s*<img[^>]*>`).ReplaceAllString(string(page), "")
		s.record(&s.browser, map[string]any{"page": text, "status": resp.StatusCode, "headers": headers})
	}
}

func (s *issuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/browser" {
		s.visits.Add(1)
		go s.visit(string(body))
		return
	}
	target := r.Header.Get("X-Recorded-Url")
	headers := map[string]string{}
	for _, k := range []string{"Accept", "Content-Type", "User-Agent", "Authorization"} {
		if v := r.Header.Get(k); v != "" {
			headers[k] = v
		}
	}
	s.record(&s.requests, map[string]any{"method": r.Method, "url": target, "headers": headers, "body": string(body)})
	w.Header().Set("Content-Type", "application/json")
	if queue := s.answers[target]; len(queue) > 0 {
		s.answers[target] = queue[1:]
		status, text := 200, queue[0]
		if _, err := fmt.Sscanf(text, "%d ", &status); err == nil {
			text = text[4:]
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, text)
		return
	}
	form, _ := url.ParseQuery(string(body))
	var answer any
	switch target {
	case openai + ".well-known/openid-configuration":
		answer = map[string]any{"jwks_uri": openai + "jwks", "revocation_endpoint": openai + "revoke"}
	case openai + "jwks":
		answer = map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(s.key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(s.key.E)).Bytes())}}}
	case openai + "api/accounts/oauth/token":
		s.mu.Lock()
		answer = map[string]any{"access_token": "secret-access", "refresh_token": "secret-refresh", "id_token": s.idToken(form.Get("client_id")),
			"token_type": "Bearer", "expires_in": 3600, "scope": s.scope}
		s.mu.Unlock()
	case openai + "revoke":
		answer = map[string]any{}
	case "https://auth.x.ai/.well-known/openid-configuration":
		answer = map[string]any{"token_endpoint": xaiServer + "token", "device_authorization_endpoint": xaiServer + "device/code"}
	case xaiServer + "device/code":
		answer = map[string]any{"device_code": "secret-device", "user_code": "ABCD-1234", "verification_uri": "https://x.ai/device",
			"verification_uri_complete": "https://x.ai/device?code=ABCD-1234", "expires_in": 600, "interval": 1}
	case xaiServer + "token":
		answer = map[string]any{"access_token": "secret-access", "refresh_token": "secret-refresh", "expires_in": 21600, "scope": "granted"}
	default:
		s.t.Errorf("request to %q", target)
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// RoundTrip sends the port's requests where the reference's go.
func (s *issuer) RoundTrip(r *http.Request) (*http.Response, error) {
	out := r.Clone(r.Context())
	out.Header.Set("X-Recorded-Url", r.URL.String())
	out.URL, _ = url.Parse(s.url)
	out.Host = ""
	resp, err := http.DefaultTransport.RoundTrip(out)
	if resp != nil {
		resp.Request = r
	}
	return resp, err
}

type signInCase struct {
	files    map[string]string
	callback map[string]string
	claims   map[string]any
	scope    string
	answers  map[string][]string
	commands []string
}

const (
	chatgptFile = ".hindsight/chatgpt/credentials.json"
	cloudFile   = ".hindsight/cloud/credentials.json"
	tokenURL    = openai + "api/accounts/oauth/token"
)

func chatgptLogin(subject, client, scope string) string {
	return fmt.Sprintf(`{"email":"b@example.com","issuer":"https://auth.openai.com","subject":%q,"client_id":%q,"ext_agent_host_id":"urn:uuid:laptop",`+
		`"id_token":"secret-id","access_token":"secret-old","refresh_token":"secret-old-refresh","token_type":"Bearer","expires_in":3600,`+
		`"scopes":[%q,"openid"],"saved_at":"2026-10-09T00:00:00Z"}`, subject, client, scope)
}

func signInCases() map[string]signInCase {
	stored := func(subject, client, scope string) map[string]string {
		return map[string]string{chatgptFile: chatgptLogin(subject, client, scope)}
	}
	const plan = "chatgpt.tokens.use.direct"
	return map[string]signInCase{
		"chatgpt": {commands: []string{"chatgpt status", "chatgpt login --port 0", "chatgpt status", "chatgpt login --port 0", "chatgpt logout",
			"chatgpt status", "chatgpt login --port 0 --no-browser"}},
		"chatgpt consent":        {files: stored("user-1", "oaiapp_1", plan), commands: []string{"chatgpt login --port 0 --enable-plan-usage --no-browser"}},
		"chatgpt scope declined": {scope: "openid email", commands: []string{"chatgpt login --port 0", "chatgpt status", "chatgpt login --port 0"}},
		"chatgpt access denied":  {callback: map[string]string{"error": "access_denied"}, commands: []string{"chatgpt login --port 0", "chatgpt status"}},
		"chatgpt other failure":  {callback: map[string]string{"error": "server_error"}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt no code":        {callback: map[string]string{"code": ""}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt no client":      {callback: map[string]string{"client_id": ""}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt other client":   {files: stored("user-1", "oaiapp_2", plan), commands: []string{"chatgpt login --port 0"}},
		"chatgpt other account":  {files: stored("user-2", "oaiapp_1", plan), commands: []string{"chatgpt login --port 0", "chatgpt status"}},
		"chatgpt exchange fails": {answers: map[string][]string{tokenURL: {`400 {"error":"invalid_grant","error_description":"secret text"}`}},
			commands: []string{"chatgpt login --port 0", "chatgpt status", "chatgpt login --port 0"}},
		"chatgpt no refresh token": {answers: map[string][]string{tokenURL: {`{"access_token":"secret-access"}`}}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt endpoint elsewhere": {answers: map[string][]string{openai + ".well-known/openid-configuration": {`{"jwks_uri":"https://evil.example/jwks"}`}},
			commands: []string{"chatgpt login --port 0"}},
		"chatgpt wrong nonce":    {claims: map[string]any{"nonce": "other"}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt wrong audience": {claims: map[string]any{"aud": "other"}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt wrong issuer":   {claims: map[string]any{"iss": "https://evil.example"}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt expired":        {claims: map[string]any{"exp": 1000}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt no subject":     {claims: map[string]any{"sub": nil}, commands: []string{"chatgpt login --port 0"}},
		"chatgpt import": {files: map[string]string{"laptop.json": chatgptLogin("user-1", "oaiapp_1", plan), "other.json": chatgptLogin("user-2", "oaiapp_1", plan),
			"broken.json": "{", "empty.json": "{}"},
			commands: []string{"chatgpt login --from-file ~/laptop.json", "chatgpt status", "chatgpt login --from-file ~/other.json",
				"chatgpt login --from-file ~/other.json --force", "chatgpt login --from-file ~/" + chatgptFile, "chatgpt login --from-file ~/broken.json",
				"chatgpt login --from-file ~/empty.json", "chatgpt login --from-file ~/missing.json", "chatgpt logout --local-only"}},
		"chatgpt revocation refused": {files: stored("user-1", "oaiapp_1", plan), answers: map[string][]string{openai + "revoke": {"400 {}"}},
			commands: []string{"chatgpt logout", "chatgpt logout"}},
		"chatgpt revocation retried": {files: stored("user-1", "oaiapp_1", plan), answers: map[string][]string{openai + "revoke": {"500 {}"}},
			commands: []string{"chatgpt logout"}},
		"chatgpt logout without a login": {commands: []string{"chatgpt logout"}},

		"cloud":                 {commands: []string{"cloud status", "cloud login", "cloud status", "cloud login --no-browser", "cloud logout", "cloud status", "cloud logout"}},
		"cloud no key":          {callback: map[string]string{"key": ""}, commands: []string{"cloud login", "cloud status"}},
		"cloud no organization": {callback: map[string]string{"org_name": ""}, commands: []string{"cloud login", "cloud status"}},
		"cloud import": {files: map[string]string{"laptop.json": `{"api_key": "hsk_copied_9999", "org_name": "Acme"}`, "broken.json": "{"},
			commands: []string{"cloud login --from-file ~/laptop.json", "cloud status", "cloud login --from-file ~/" + cloudFile,
				"cloud login --from-file ~/missing.json", "cloud login --from-file ~/broken.json"}},

		"xai": {answers: map[string][]string{xaiServer + "token": {`400 {"error":"authorization_pending"}`}},
			commands: []string{"xai-oauth login", "xai-oauth login --token-path ~/other/xai.json"}},
		"xai expired": {answers: map[string][]string{xaiServer + "token": {`400 {"error":"expired_token"}`}}, commands: []string{"xai-oauth login"}},
		"xai denied":  {answers: map[string][]string{xaiServer + "token": {`400 {"error":"access_denied"}`}}, commands: []string{"xai-oauth login"}},
		"xai odd answers": {answers: map[string][]string{xaiServer + "token": {`500 {}`, `502 <html>`, `{"access_token":"secret"}`, `{}`}},
			commands: []string{"xai-oauth login", "xai-oauth login", "xai-oauth login", "xai-oauth login"}},
		"xai no device code": {answers: map[string][]string{xaiServer + "device/code": {`400 {}`, `{"user_code":"A"}`, `[]`, `<html>`}},
			commands: []string{"xai-oauth login", "xai-oauth login", "xai-oauth login", "xai-oauth login"}},
		"xai endpoint elsewhere": {answers: map[string][]string{"https://auth.x.ai/.well-known/openid-configuration": {
			`{"token_endpoint":"https://evil.example/token"}`, `500 {}`, `{}`, `{"token_endpoint":"http://auth.x.ai/token"}`}},
			commands: []string{"xai-oauth login", "xai-oauth login", "xai-oauth login", "xai-oauth login"}},
	}
}

// random are the parts of a result that no two runs share.
var random = []struct {
	pattern *regexp.Regexp
	name    string
}{
	// The reference's sign-in names its HTTP library here, its refresh names Hindsight; the port always the latter.
	{regexp.MustCompile(`^Python/\S+ aiohttp/\S+$`), "hindsight/1.4.1"},
	{regexp.MustCompile(`eyJ[\w-]+\.[\w-]+\.[\w-]+`), "{id_token}"},
	{regexp.MustCompile(`((?:state|nonce|code_challenge|code_verifier)=)[\w-]{43,}`), "$1{random}"},
	{regexp.MustCompile(`[\da-f]{8}-[\da-f]{4}-4[\da-f]{3}-[\da-f]{4}-[\da-f]{12}`), "{uuid}"},
	{regexp.MustCompile(`(127\.0\.0\.1(?::|%3A)|[?&]port=)\d+`), "$1{port}"},
	{regexp.MustCompile(`(&host=)[^&\s"]+`), "$1{host}"},
	{regexp.MustCompile(`"(expires_at|obtained_at)": \d+(\.\d+)?`), `"$1": 0`},
	{regexp.MustCompile(`20\d\d-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|\+00:00)`), "{time}$2"},
}

// runSignIn runs the commands of c one after the other in one home directory. command returns the exit code and the output.
func runSignIn(t *testing.T, key *rsa.PrivateKey, c signInCase, command func(s *issuer, home string, argv []string) (int, string, string)) any {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HINDSIGHT_API_LLM_CHATGPT_HOME", "HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	for name, text := range c.files {
		writeTree(t, filepath.Join(home, name), text)
	}
	s := &issuer{t: t, key: key, callback: c.callback, claims: c.claims, scope: c.scope, answers: map[string][]string{}}
	maps.Copy(s.answers, c.answers)
	if s.scope == "" {
		s.scope = planScopes
	}
	srv := httptest.NewServer(s)
	defer srv.Close()
	s.url = srv.URL
	var steps []any
	for _, line := range c.commands {
		s.browser, s.requests = []any{}, []any{}
		argv := strings.Fields(strings.ReplaceAll(line, "~", home))
		code, out, errOut := command(s, home, argv)
		s.visits.Wait()
		if err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.Contains(path, "/.hindsight/") && filepath.Ext(path) != ".lock" {
				if info, _ := d.Info(); info.Mode().Perm() != 0o600 && c.files[strings.TrimPrefix(path, home+"/")] == "" {
					t.Errorf("%s: %s has mode %v", line, path, info.Mode())
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, map[string]any{"command": line, "exit": code, "out": out, "err": errOut, "browser": s.browser, "requests": s.requests, "files": readTree(t, home, c.files)})
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = json.Unmarshal(raw, &steps)
	if err := enc.Encode(steps); err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(plain.String(), home, "{home}")
	var out any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return hideRandom(out)
}

func hideRandom(v any) any {
	switch x := v.(type) {
	case string:
		for _, r := range random {
			x = r.pattern.ReplaceAllString(x, r.name)
		}
		return x
	case []any:
		for i := range x {
			x[i] = hideRandom(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = hideRandom(x[k])
		}
	}
	return v
}

func writeTree(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readTree is every file under home but those of the case that did not change.
func readTree(t *testing.T, home string, given map[string]string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) == ".lock" {
			return err
		}
		b, err := os.ReadFile(path)
		if name := strings.TrimPrefix(path, home+"/"); given[name] != string(b) {
			files[name] = string(b)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

type terminal struct {
	bytes.Buffer
	link func(string) bool
}

var signInLink = regexp.MustCompile(`https://\S+[?&]state=\S+`)

func (w *terminal) Write(p []byte) (int, error) {
	if link := signInLink.FindString(string(p)); link != "" && w.link != nil {
		w.link(link)
	}
	return w.Buffer.Write(p)
}

func goSignIn(s *issuer, home string, argv []string) (int, string, string) {
	visit := func(link string) bool {
		s.visits.Add(1)
		go s.visit(link)
		return true
	}
	var out terminal
	var errOut bytes.Buffer
	if slices.Contains(argv, "--no-browser") {
		out.link = visit
	}
	c := &cli{environ: []string{"HINDSIGHT_API_LLM_PROVIDER=mock", "HOME=" + home}, in: bufio.NewReader(strings.NewReader("")), out: &out, errOut: &errOut,
		openBrowser: visit, transport: s}
	return c.run(argv), out.String(), errOut.String()
}

func pySignIn(t *testing.T, pool *oracle.Pool) func(*issuer, string, []string) (int, string, string) {
	return func(s *issuer, home string, argv []string) (int, string, string) {
		var res struct {
			Exit     int
			Out, Err string
		}
		args := map[string]any{"argv": argv, "home": home, "url": s.url, "env": map[string]string{"HINDSIGHT_API_LLM_PROVIDER": "mock",
			"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "tei", "HINDSIGHT_API_EMBEDDINGS_TEI_URL": "http://127.0.0.1:1", "HINDSIGHT_API_RERANKER_PROVIDER": "rrf"}}
		if err := pool.CallInto(context.Background(), "signin.run", args, &res); err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return res.Exit, res.Out, res.Err
	}
}

// TestGoldenSignIn: against the same authorization server and browser the sign-in commands print, send and store what
// the reference's do.
func TestGoldenSignIn(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cases := signInCases()
	if *updateSignIn {
		pool := oracletest.Pool(t, oracle.Options{Procs: 1})
		want := map[string]any{}
		for name, c := range cases {
			want[name] = runSignIn(t, key, c, pySignIn(t, pool))
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		if err := enc.Encode(want); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(signInGolden, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(signInGolden)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][]map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Errorf("%d goldens for %d cases", len(want), len(cases))
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for i, step := range runSignIn(t, key, c, goSignIn).([]any) {
				got := step.(map[string]any)
				for _, field := range []string{"exit", "out", "err", "browser", "requests", "files"} {
					g, w := indented(got[field]), indented(want[name][i][field])
					if g != w {
						at := 0
						for at < min(len(g), len(w)) && g[at] == w[at] {
							at++
						}
						at = max(0, at-80)
						t.Errorf("%s: %s\n    go …%.600s\npython …%.600s", got["command"], field, g[min(at, len(g)):], w[min(at, len(w)):])
					}
				}
			}
		})
	}
}

func indented(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}
