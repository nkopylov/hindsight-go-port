package filestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/azuretest"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
)

// fake is a bucket and what the tests need of its server.
type fake struct {
	*Bucket
	objects  map[string][]byte
	requests func() []string
	before   *func(http.ResponseWriter, *http.Request) bool
	headers  *[]http.Header
}

func gcsSettings(key string) *config.StaticConfig {
	bucket := "bucket"
	return &config.StaticConfig{FileStorageType: "gcs", FileStorageGcsBucket: &bucket, FileStorageGcsServiceAccountKey: &key}
}

func azureSettings(key string) *config.StaticConfig {
	container, account := "bucket", "acct"
	return &config.StaticConfig{FileStorageType: "azure", FileStorageAzureContainer: &container, FileStorageAzureAccountName: &account, FileStorageAzureAccountKey: &key}
}

func openGCS(t *testing.T) (*GCS, *s3test.Server) {
	t.Helper()
	f := s3test.New(t)
	g, _, err := newGCS(gcsSettings(s3test.ServiceAccount(t)), f.GCSEnviron(""))
	if err != nil {
		t.Fatal(err)
	}
	g.backoff = 0
	return g, f
}

func openAzure(t *testing.T, key string, environ ...string) (*Azure, *azuretest.Server) {
	t.Helper()
	f := azuretest.New(t)
	for i := range environ {
		environ[i] = strings.ReplaceAll(environ[i], "URL", f.URL)
	}
	a, _, err := newAzure(azureSettings(key), append(f.Environ(), environ...))
	if err != nil {
		t.Fatal(err)
	}
	a.backoff = 0
	return a, f
}

func fakes(t *testing.T) map[string]fake {
	g, gf := openGCS(t)
	a, af := openAzure(t, azuretest.Key)
	return map[string]fake{
		"GCS":            {&g.Bucket, gf.Objects, gf.Requests, &gf.Before, &gf.Headers},
		"MicrosoftAzure": {&a.Bucket, af.Objects, af.Requests, &af.Before, &af.Headers},
	}
}

func TestBuckets(t *testing.T) {
	for kind, f := range fakes(t) {
		t.Run(kind, func(t *testing.T) {
			ctx, key := t.Context(), "t/a%2Eb é~(1)+=&/k"
			for _, size := range []int{0, 5, 5<<20 + 1, 10<<20 - 1, 10 << 20, 20<<20 + 3} {
				want := randomBytes(size)
				for how, put := range map[string]func() error{
					"put":    func() error { return f.Put(ctx, key, want) },
					"stream": func() error { return f.PutStream(ctx, key, iotest.HalfReader(bytes.NewReader(want))) },
				} {
					delete(f.objects, key)
					if err := put(); err != nil {
						t.Fatalf("%s %d: %v", how, size, err)
					}
					if !bytes.Equal(f.objects[key], want) {
						t.Errorf("%s %d: %d bytes under the key", how, size, len(f.objects[key]))
					}
					if got, err := f.Get(ctx, key); err != nil || !bytes.Equal(got, want) {
						t.Errorf("%s %d: Get = %d bytes, %v", how, size, len(got), err)
					}
				}
				if n, err := f.Size(ctx, key); err != nil || n != int64(size) {
					t.Errorf("Size = %d, %v", n, err)
				}
			}
			if err := f.Copy(ctx, key, "copy"); err != nil || len(f.objects["copy"]) != 20<<20+3 {
				t.Errorf("Copy: %v", err)
			}
			if err := f.Delete(ctx, key); err != nil || f.objects[key] != nil {
				t.Errorf("Delete: %v", err)
			}
			if err := f.Delete(ctx, key); err != nil {
				t.Errorf("Delete of a missing file: %v", err)
			}
			var missing *NotFoundError
			if _, err := f.Get(ctx, key); !errors.As(err, &missing) || missing.Key != key {
				t.Errorf("Get: %v", err)
			}
			if _, err := f.Size(ctx, key); !errors.As(err, &missing) {
				t.Errorf("Size: %v", err)
			}
			if err := f.CopyTo(ctx, key, io.Discard); !errors.As(err, &missing) {
				t.Errorf("CopyTo: %v", err)
			}
			if err := f.Copy(ctx, key, "x"); !errors.As(err, &missing) || f.objects["x"] != nil {
				t.Errorf("Copy: %v", err)
			}
		})
	}
}

func TestBucketsDeletePrefix(t *testing.T) {
	for kind, f := range fakes(t) {
		t.Run(kind, func(t *testing.T) {
			n := map[string]int{"GCS": 5, "MicrosoftAzure": 700}[kind]
			for i := range n {
				f.objects[fmt.Sprintf("t/a/%03d", i)] = []byte("x")
			}
			f.objects["t/ab"] = []byte("x")
			if got, err := f.DeletePrefix(t.Context(), "t/a/"); err != nil || got != int64(n) {
				t.Errorf("DeletePrefix = %d, %v", got, err)
			}
			if left := slices.Collect(maps.Keys(f.objects)); !slices.Equal(left, []string{"t/ab"}) {
				t.Errorf("left: %v", left)
			}
			if got, err := f.DeletePrefix(t.Context(), "none"); err != nil || got != 0 {
				t.Errorf("DeletePrefix = %d, %v", got, err)
			}
		})
	}
}

func TestBucketsFailedStreamIsCleanedUp(t *testing.T) {
	want := map[string][]string{
		"GCS":            {"DELETE /bucket/k?uploadId=u%2B1", "DELETE /bucket/k"},
		"MicrosoftAzure": {"POST /acct/bucket?comp=batch&restype=container"},
	}
	for kind, f := range fakes(t) {
		t.Run(kind, func(t *testing.T) {
			f.objects["k"] = []byte("old")
			broken := errors.New("Stream aborted prematurely")
			err := f.PutStream(t.Context(), "k", io.MultiReader(bytes.NewReader(randomBytes(11<<20)), iotest.ErrReader(broken)))
			log := f.requests()
			if want := want[kind]; !errors.Is(err, broken) || f.objects["k"] != nil || !slices.Equal(log[len(log)-len(want):], want) {
				t.Errorf("%v, requests %q", err, log)
			}
		})
	}
}

func TestBucketsErrors(t *testing.T) {
	for kind, f := range fakes(t) {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			for status, want := range map[int]string{
				401: "The operation lacked valid authentication credentials for path k: Error performing PUT ",
				403: "The operation lacked the necessary privileges to complete for path k: Error performing PUT ",
				404: "Object at location k not found: Error performing PUT ",
				409: "Object at location k already exists: Error performing PUT ",
				412: "Request precondition failure for path k: Error performing PUT ",
				400: "Generic " + kind + " error: Error performing PUT ",
			} {
				*f.before = func(w http.ResponseWriter, _ *http.Request) bool {
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "why")
					return true
				}
				n := len(f.requests())
				err := f.Put(ctx, "k", nil)
				var refused *BucketError
				if !errors.As(err, &refused) || refused.Status != status || !strings.HasPrefix(err.Error(), want) ||
					!strings.HasSuffix(err.Error(), fmt.Sprintf(" - Server returned non-2xx status code: %d %s: why", status, http.StatusText(status))) || len(f.requests()) != n+1 {
					t.Errorf("%d: %v", status, err)
				}
			}
			if _, err := f.DeletePrefix(ctx, "p/"); err == nil || !strings.HasPrefix(err.Error(), "Generic "+kind+" error: Error performing list request: Error performing GET ") {
				t.Errorf("DeletePrefix: %v", err)
			}
			fail, n := 10, len(f.requests())
			*f.before = func(w http.ResponseWriter, _ *http.Request) bool {
				if fail--; fail >= 0 {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				return fail >= 0
			}
			if err := f.Put(ctx, "k", []byte("x")); err != nil || len(f.requests()) != n+11 {
				t.Errorf("%v after %d requests", err, len(f.requests())-n)
			}
		})
	}
}

func TestBucketsReadGoesOnAfterABreak(t *testing.T) {
	for kind, f := range fakes(t) {
		t.Run(kind, func(t *testing.T) {
			want := randomBytes(1 << 20)
			f.objects["k"] = want
			*f.before = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Header.Get("Range") != "" {
					return false
				}
				w.Header().Set("ETag", `"e"`)
				w.Header().Set("Content-Length", strconv.Itoa(len(want)))
				_, _ = w.Write(want[:300_000])
				panic(http.ErrAbortHandler)
			}
			if got, err := f.Get(t.Context(), "k"); err != nil || !bytes.Equal(got, want) {
				t.Errorf("Get = %d bytes, %v", len(got), err)
			}
			if r := (*f.headers)[len(*f.headers)-1].Get("Range"); r != "bytes=300000-1048575" {
				t.Errorf("Range %q", r)
			}
		})
	}
}

func TestBucketsDownloadURLNamesTheObject(t *testing.T) {
	for kind, f := range fakes(t) {
		for _, key := range []string{"b/plain-bank/t.zip", "b/Express%20AI%20%E2%80%94%20Trial/t.zip", "b/team%2Enotes/t.zip"} {
			raw, err := f.DownloadURL(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			if u, err := url.Parse(raw); err != nil || !strings.HasSuffix(u.Path, "/bucket/"+key) || u.Query().Get("X-Goog-Signature")+u.Query().Get("sig") == "" {
				t.Errorf("%s: %s", kind, raw)
			}
		}
	}
}

// TestAzureSignatures: the expected values are what Hindsight 1.4.1 with obstore 0.12.1 sent.
func TestAzureSignatures(t *testing.T) {
	a, _ := openAzure(t, azuretest.Key)
	request := func(method, target, date string, length int64, header ...string) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		r.ContentLength = length
		r.Header.Set("Date", date)
		r.Header.Set("X-Ms-Version", azureVersion)
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		return r
	}
	const first, second = "Thu, 24 Dec 2026 07:22:26 GMT", "Thu, 24 Dec 2026 07:23:27 GMT"
	for want, r := range map[string]*http.Request{
		"4N4uF9wIuTll6XWJwMACO/FGvkdMsjT0nnJdgq2JpUE=": request("PUT", "/acct/bucket/t/a%252Eb%20%C3%A9~(1)+=&", first, 5, "X-Ms-Blob-Type", "BlockBlob"),
		"QJzO0Jo0OvXBDC6nHji4O8jc56BR1A7oMQKgIqw/f24=": request("GET", "/acct/bucket?restype=container&comp=list&prefix=t%2Fa%2F&marker=2", first, 0),
		"d3WBNOsRnwoFgZIkJ6MNgVicPpn9LOYZrx4JbGIavAo=": request("POST", "/acct/bucket?restype=container&comp=batch", first, 345,
			"Content-Type", "multipart/mixed; boundary=batch_5pBIxvyvjErJlkQevkmTVg"),
		"381q8Z3b6ID8QlsXBt6XrO4BPlH2+Q0GuO1LsNLdn4M=": request("DELETE", "/acct/bucket/sb", first, 0),
		"HPi+9cjM6Kz8a/1CaOZnT5GwbAV6UiUhvi6ZtSnr/vs=": request("GET", "/acct/bucket/k", second, 0, "Range", "bytes=300000-1048575"),
	} {
		if got := a.sharedKey(r); got != "SharedKey acct:"+want {
			t.Errorf("%s %s: %s, want %s", r.Method, r.URL, got, want)
		}
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for want, raw := range map[string]string{
		"Dgpmc2ovBewiBW9xJTmA0/TiwUEOoeSS/YHzsIqfrns=": a.signedURL("k", at("2026-12-24T07:23:27Z"), a.key, nil),
		"++VQl6/5RiyJm9CbM1H2bz51XeHc52jsMmzPBfCvBzM=": a.signedURL("k", at("2026-12-24T07:23:58Z"), bytes.Repeat([]byte("v"), 32),
			&delegationKey{SignedOid: "oid", SignedTid: "tid", SignedStart: "2026-12-24T07:00:00Z", SignedExpiry: "2026-12-24T19:00:00Z", SignedService: "b", SignedVersion: "2023-11-03"}),
		// obstore signs the name as it is in the URL, but Azure's documentation asks for the decoded one.
		"MBUTh4Kph5tOC/rqWMgMRvW0YcyjTP0BgoP3WcRFudE=": a.signedURL("t/a%2Eb é", at("2026-12-24T07:22:26Z"), a.key, nil),
	} {
		if u, err := url.Parse(raw); err != nil || u.Query().Get("sig") != want {
			t.Errorf("%s, want %s", raw, want)
		}
	}
}

func TestAzureCredentials(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := []string{"AZURE_CLIENT_ID=cid", "AZURE_TENANT_ID=tid", "AZURE_AUTHORITY_HOST=URL"}
	secret, workload, sas, msi := "AZURE_CLIENT_SECRET=s&", "AZURE_FEDERATED_TOKEN_FILE="+file, "AZURE_STORAGE_SAS_TOKEN=?sv=1&sig=a%2Bb", "AZURE_MSI_ENDPOINT=URL/token"
	const get, login = "GET /acct/bucket/k", "POST /tid/oauth2/v2.0/token"
	identity := "GET /token?api-version=2019-08-01&resource=https%3A%2F%2Fstorage.azure.com"
	for _, c := range []struct {
		name, key string
		environ   []string
		requests  []string
		auth      string // of the last one
		url       string // the error of DownloadURL
	}{
		{"token first", azuretest.Key, []string{"AZURE_STORAGE_TOKEN=ttt"}, []string{get}, "Bearer ttt", ""},
		{"key before sas", azuretest.Key, []string{sas}, []string{get}, "SharedKey acct:", ""},
		{"key variable", "", []string{"AZURE_STORAGE_MASTER_KEY=" + azuretest.Key}, []string{get}, "SharedKey acct:", ""},
		{"workload identity before secret", "", append([]string{secret, workload, sas}, client...), []string{login, get}, "Bearer tok", ""},
		{"secret before sas", "", append([]string{secret, sas}, client...), []string{login, get}, "Bearer tok", ""},
		{"sas", "", []string{sas, msi}, []string{get + "?sig=a%2Bb&sv=1"}, "", "Generic MicrosoftAzure error: Generating SAS keys with SAS tokens auth is not supported"},
		{"managed identity", "", []string{msi}, []string{identity, get}, "Bearer tok", ""},
		{"App Service", "", []string{"IDENTITY_ENDPOINT=URL/token", "IDENTITY_HEADER=h"}, []string{identity, get}, "Bearer tok", ""},
		{"identity by client", "", []string{msi, "AZURE_CLIENT_ID=c"}, []string{strings.Replace(identity, "&", "&client_id=c&", 1), get}, "Bearer tok", ""},
		{"identity by object", "", []string{msi, "AZURE_CLIENT_ID=c", "AZURE_OBJECT_ID=o"}, []string{strings.Replace(identity, "&", "&object_id=o&", 1), get}, "Bearer tok", ""},
		{"no signature", azuretest.Key, []string{"AZURE_SKIP_SIGNATURE=true"}, []string{get}, "", "Generic MicrosoftAzure error: Generating SAS keys while skipping signatures is not supported"},
		{"chosen", azuretest.Key, []string{sas, "AZURE_CREDENTIAL_TYPE=sas_token"}, []string{get + "?sig=a%2Bb&sv=1"}, "", "Generic MicrosoftAzure error: Generating SAS keys with SAS tokens auth is not supported"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, f := openAzure(t, c.key, c.environ...)
			f.Put("k", "x")
			for range 2 { // a token is asked for once
				if _, err := a.Get(t.Context(), "k"); err != nil {
					t.Fatal(err)
				}
			}
			if want := append(c.requests, c.requests[len(c.requests)-1]); !slices.Equal(f.Requests(), want) {
				t.Errorf("requests %q, want %q", f.Requests(), want)
			}
			if got := f.Headers[len(f.Headers)-1].Get("Authorization"); !strings.HasPrefix(got, c.auth) || (got == "") != (c.auth == "") {
				t.Errorf("Authorization %q", got)
			}
			u, err := a.DownloadURL(t.Context(), "k")
			if c.url == "" && (err != nil || !strings.Contains(u, "sig=")) || c.url != "" && (err == nil || err.Error() != c.url) {
				t.Errorf("DownloadURL = %s, %v", u, err)
			}
			if err := a.Delete(t.Context(), "k"); err != nil || len(f.Keys()) != 0 {
				t.Errorf("Delete: %v", err)
			}
		})
	}
	a, f := openAzure(t, "", append([]string{secret}, client...)...)
	f.Before = func(w http.ResponseWriter, _ *http.Request) bool { http.Error(w, "invalid_client", 400); return true }
	if err := a.Put(t.Context(), "k", nil); err == nil || !strings.HasPrefix(err.Error(), "Generic MicrosoftAzure error: Error performing token request: Error performing POST ") {
		t.Errorf("a refused login: %v", err)
	}
}

func TestAzureEncryptionKey(t *testing.T) {
	a, f := openAzure(t, azuretest.Key, "AZURE_STORAGE_ENCRYPTION_KEY="+azuretest.Key)
	if err := a.PutStream(t.Context(), "k", bytes.NewReader(randomBytes(11<<20))); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(t.Context(), "k"); err != nil {
		t.Fatal(err)
	}
	for i, h := range f.Headers {
		if h.Get("X-Ms-Encryption-Key-Sha256") != "XjGPjPnL4kmjCBK4yhMtaR3tepGZFBNVjbV1hXX14B8=" {
			t.Errorf("no key in %s", f.Log[i])
		}
	}
	if _, err := a.DownloadURL(t.Context(), "k"); err == nil || !strings.HasPrefix(err.Error(), "Operation not supported: ") {
		t.Errorf("DownloadURL: %v", err)
	}
}

func TestAzureRefusedDelete(t *testing.T) {
	a, f := openAzure(t, azuretest.Key)
	answer := "HTTP/1.1 403 This request is not authorized\r\nContent-Length: 0\r\n\r\n"
	f.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Type", "multipart/mixed; boundary=b")
		_, _ = io.WriteString(w, "--b\r\nContent-Type: application/http\r\nContent-ID: 0\r\n\r\n"+answer+"\r\n--b--\r\n")
		return true
	}
	if err := a.Delete(t.Context(), "k"); err == nil || err.Error() != "Generic MicrosoftAzure error: Bulk delete request failed for key k: This request is not authorized (code: 403)" {
		t.Errorf("%v", err)
	}
	answer = "HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n"
	if err := a.deleteAll(t.Context(), []string{"k", "l"}); err == nil {
		t.Error("one answer for two files is enough")
	}
}

func TestGCSCredentials(t *testing.T) {
	for _, name := range []string{"HOME", "CLOUDSDK_CONFIG"} {
		t.Setenv(name, t.TempDir())
	}
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"adc","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer token.Close()
	account := func(name string) (string, string) {
		key := strings.NewReplacer("files@p", name+"@p", "http://127.0.0.1:1/token", token.URL).Replace(s3test.ServiceAccount(t))
		file := filepath.Join(t.TempDir(), "key.json")
		if err := os.WriteFile(file, []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
		return key, file
	}
	own, file := account("own")
	_, adc := account("adc")
	const none = "/none"
	for _, c := range []struct {
		name, key, adc string
		environ        []string
		auth, signer   string
	}{
		{"setting", own, adc, nil, "Bearer ey", "own"},
		{"token before the key", own, adc, []string{"GOOGLE_BEARER_TOKEN=b"}, "Bearer b", "own"},
		{"defaults", "", adc, []string{"GOOGLE_BEARER_TOKEN=b"}, "Bearer adc", "adc"},
		{"defaults before the file", "", adc, []string{"GOOGLE_SERVICE_ACCOUNT=" + file}, "Bearer adc", "own"},
		{"file", "", none, []string{"GOOGLE_SERVICE_ACCOUNT_PATH=" + file}, "Bearer ey", "own"},
		{"token", "", none, []string{"GOOGLE_BEARER_TOKEN=b"}, "Bearer b", ""},
		{"no signature", own, adc, []string{"GOOGLE_SKIP_SIGNATURE=true"}, "", "own"},
		{"nothing", "", none, nil, "error", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", c.adc)
			f := s3test.New(t)
			f.Put("k", "x")
			g, _, err := newGCS(gcsSettings(c.key), append(f.GCSEnviron(""), c.environ...))
			if err != nil {
				t.Fatal(err)
			}
			g.backoff = 0
			if _, err := g.Get(t.Context(), "k"); c.auth == "error" {
				if err == nil || !strings.HasPrefix(err.Error(), "Generic GCS error: Google sign-in: ") {
					t.Errorf("Get: %v", err)
				}
			} else if err != nil {
				t.Errorf("Get: %v", err)
			} else if got := f.Headers[0].Get("Authorization"); !strings.HasPrefix(got, c.auth) || (got == "") != (c.auth == "") {
				t.Errorf("Authorization %q", got)
			}
			u, err := g.DownloadURL(t.Context(), "k")
			if (err == nil) != (c.signer != "") || !strings.Contains(u, c.signer) {
				t.Errorf("DownloadURL = %s, %v", u, err)
			}
		})
	}
}

func TestCheckBuckets(t *testing.T) {
	key, bare := s3test.ServiceAccount(t), gcsSettings("")
	bare.FileStorageGcsBucket = nil
	noContainer, noAccount := azureSettings(""), azureSettings("")
	noContainer.FileStorageAzureContainer, noAccount.FileStorageAzureAccountName = nil, nil
	for _, c := range []struct {
		cfg     *config.StaticConfig
		environ []string
		want    string
	}{
		{gcsSettings(key), nil, ""},
		{gcsSettings(""), nil, ""},
		{bare, nil, "HINDSIGHT_API_FILE_STORAGE_GCS_BUCKET is required for GCS storage"},
		{gcsSettings("{}"), nil, "Generic GCS error: GCP credential error: Unable to decode service account file: "},
		{gcsSettings(key), []string{"GOOGLE_BASE_URL=http://x"}, "the Google Cloud Storage endpoint http://x is not https: set GOOGLE_ALLOW_HTTP=true"},
		{azureSettings(azuretest.Key), nil, ""},
		{azureSettings(""), nil, ""},
		{noAccount, []string{"AZURE_STORAGE_USE_EMULATOR=true"}, ""},
		{noContainer, nil, "HINDSIGHT_API_FILE_STORAGE_AZURE_CONTAINER is required for Azure storage"},
		{noAccount, nil, "Generic MicrosoftAzure error: Account must be specified"},
		{azureSettings("###"), nil, "Generic MicrosoftAzure error: Invalid Access Key: "},
		{azureSettings(""), []string{"AZURE_STORAGE_SAS_TOKEN=zz"}, "Generic MicrosoftAzure error: Missing component in SAS query pair"},
		{azureSettings(""), []string{"AZURE_CREDENTIAL_TYPE=zz"}, "Generic MicrosoftAzure error: Unknown credential type: 'zz'. Supported values: auto, bearer_token, "},
		{azureSettings(""), []string{"AZURE_CREDENTIAL_TYPE=access_key"}, "Generic MicrosoftAzure error: Credential type 'access_key' was requested but required configuration is missing"},
		{azureSettings(""), []string{"AZURE_USE_AZURE_CLI=true"}, "AZURE_USE_AZURE_CLI is not supported"},
	} {
		if _, err := Check(c.cfg, c.environ); (err == nil) != (c.want == "") || err != nil && !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.environ, err, c.want)
		}
	}
	for cfg, name := range map[*config.StaticConfig]string{gcsSettings(key): "GOOGLE_PROXY_URL", azureSettings(""): "AZURE_TIMEOUT"} {
		if w, err := Check(cfg, []string{name + "=x"}); err != nil || len(w) != 1 {
			t.Errorf("warnings %q, %v", w, err)
		}
	}
}

func TestBucketsCancelled(t *testing.T) {
	for kind, f := range fakes(t) {
		ctx, cancel := context.WithCancel(t.Context())
		*f.before = func(http.ResponseWriter, *http.Request) bool { cancel(); return true }
		if _, err := f.Get(ctx, "k"); !errors.Is(err, context.Canceled) || len(f.requests()) != 1 {
			t.Errorf("%s: %v after %d requests", kind, err, len(f.requests()))
		}
	}
}

func TestAzureKeepsTheSharedAccessSignatureOutOfErrors(t *testing.T) {
	a, f := openAzure(t, "", "AZURE_STORAGE_SAS_TOKEN=sv=1&sig=secret")
	f.Before = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true }
	refused := a.Put(t.Context(), "k", nil)
	f.Close()
	for _, err := range []error{refused, a.Put(t.Context(), "k", nil), a.Delete(t.Context(), "k")} {
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v", err)
		}
	}
}
