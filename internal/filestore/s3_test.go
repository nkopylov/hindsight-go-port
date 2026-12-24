package filestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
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

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
)

func randomBytes(n int) []byte {
	r := rand.NewChaCha8([32]byte{1})
	b := make([]byte, n)
	_, _ = r.Read(b)
	return b
}

func settings(endpoint string) *config.StaticConfig {
	bucket, id, secret := "bucket", "test-key", "test-secret"
	c := &config.StaticConfig{FileStorageType: "s3", FileStorageS3Bucket: &bucket, FileStorageS3AccessKeyID: &id, FileStorageS3SecretAccessKey: &secret}
	if endpoint != "" {
		c.FileStorageS3Endpoint = &endpoint
	}
	return c
}

func openFake(t *testing.T, f *s3test.Server, environ ...string) *S3 {
	t.Helper()
	s, _, err := newS3(settings(f.URL), environ)
	if err != nil {
		t.Fatal(err)
	}
	s.backoff = 0
	return s
}

func TestS3PartSizes(t *testing.T) {
	for _, c := range []struct {
		name   string
		size   int
		stream bool
		parts  []int
	}{
		{"put", 5 << 20, false, nil},
		{"put in parts", 5<<20 + 1, false, []int{5 << 20, 1}},
		{"empty", 0, false, nil},
		{"empty stream", 0, true, nil},
		{"stream", 10<<20 - 1, true, nil},
		{"stream in one part", 10 << 20, true, []int{10 << 20}},
		{"stream in parts", 20<<20 + 3, true, []int{10 << 20, 10 << 20, 3}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := s3test.New(t)
			s, want := openFake(t, f), randomBytes(c.size)
			var err error
			if c.stream {
				err = s.PutStream(t.Context(), "k", iotest.HalfReader(bytes.NewReader(want)))
			} else {
				err = s.Put(t.Context(), "k", want)
			}
			if err != nil {
				t.Fatal(err)
			}
			var parts []int
			for n := 1; f.Parts[n] != nil; n++ {
				parts = append(parts, len(f.Parts[n]))
			}
			if !slices.Equal(parts, c.parts) {
				t.Errorf("parts %v, want %v", parts, c.parts)
			}
			if got, err := s.Get(t.Context(), "k"); err != nil || !bytes.Equal(got, want) {
				t.Errorf("Get = %d bytes, %v", len(got), err)
			}
			if n, err := s.Size(t.Context(), "k"); err != nil || n != int64(c.size) {
				t.Errorf("Size = %d, %v", n, err)
			}
		})
	}
}

func TestS3FailedStreamIsCleanedUp(t *testing.T) {
	f := s3test.New(t)
	s := openFake(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	broken := errors.New("Stream aborted prematurely")
	err := s.PutStream(ctx, "k", io.MultiReader(bytes.NewReader(randomBytes(11<<20)), readFunc(func([]byte) (int, error) {
		cancel()
		return 0, broken
	})))
	if !errors.Is(err, broken) {
		t.Fatalf("error %v", err)
	}
	log := f.Requests()
	if want := []string{"DELETE /bucket/k?uploadId=u%2B1", "POST /bucket?delete="}; !slices.Equal(log[len(log)-2:], want) {
		t.Errorf("last requests %q, want %q", log, want)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestS3DeletePrefix(t *testing.T) {
	f := s3test.New(t)
	s := openFake(t, f)
	for _, k := range []string{"t/banks/a/1", "t/banks/a/2", "t/banks/a/x/3", "t/banks/ab/4"} {
		f.Objects[k] = []byte("x")
	}
	if n, err := s.DeletePrefix(t.Context(), "t/banks/a/"); err != nil || n != 3 {
		t.Errorf("DeletePrefix = %d, %v", n, err)
	}
	if len(f.Objects) != 1 || f.Objects["t/banks/ab/4"] == nil {
		t.Errorf("left: %v", f.Objects)
	}
	want := []string{"GET /bucket?list-type=2&prefix=t%2Fbanks%2Fa%2F", "POST /bucket?delete=",
		"GET /bucket?continuation-token=a%20b%2Bc&list-type=2&prefix=t%2Fbanks%2Fa%2F", "POST /bucket?delete="}
	if log := f.Requests(); !slices.Equal(log, want) {
		t.Errorf("requests %q", log)
	}
	if f.Headers[1].Get("Content-Md5") == "" || f.Headers[1].Get("X-Amz-Checksum-Sha256") == "" {
		t.Errorf("no digest in %v", f.Headers[1])
	}

	f.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		_, _ = io.WriteString(w, "<DeleteResult><Error><Key>k</Key><Code>AccessDenied</Code><Message>no</Message></Error></DeleteResult>")
		return true
	}
	if err := s.Delete(t.Context(), "k"); err == nil || err.Error() != "Generic S3 error: DeleteObjects request failed for key k: no (code: AccessDenied)" {
		t.Errorf("Delete: %v", err)
	}
}

func TestS3Retries(t *testing.T) {
	f := s3test.New(t)
	s := openFake(t, f)
	f.Objects["k"] = []byte("data")
	fail, status := 0, 0
	f.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		if fail == 0 {
			return false
		}
		fail--
		http.Error(w, "SlowDown", status)
		return true
	}
	for _, c := range []struct{ status, fail, requests int }{{503, 10, 11}, {429, 1, 2}, {408, 1, 2}} {
		fail, status, f.Log = c.fail, c.status, nil
		if b, err := s.Get(t.Context(), "k"); err != nil || string(b) != "data" || len(f.Requests()) != c.requests {
			t.Errorf("%d: %q, %v after %d requests, want %d", c.status, b, err, len(f.Requests()), c.requests)
		}
	}
	fail, status = 11, 500
	_, err := s.Get(t.Context(), "k")
	if err == nil || !strings.HasPrefix(err.Error(), "Generic S3 error: Error performing GET "+f.URL+"/bucket/k in ") ||
		!strings.Contains(err.Error(), ", after 10 retries, max_retries: 10, retry_timeout: 180s  - Server returned non-2xx status code: 500 Internal Server Error: SlowDown") {
		t.Errorf("error %v", err)
	}
	fail, status, f.Log = 1, 200, nil
	if err := s.Delete(t.Context(), "k"); err != nil || len(f.Requests()) != 2 {
		t.Errorf("an error in a 200 answer: %v after %d requests", err, len(f.Requests()))
	}
}

func TestS3Refused(t *testing.T) {
	f := s3test.New(t)
	s := openFake(t, f)
	for status, want := range map[int]string{
		401: "The operation lacked valid authentication credentials for path k: Error performing PUT ",
		403: "The operation lacked the necessary privileges to complete for path k: Error performing PUT ",
		404: "Object at location k not found: Error performing PUT ",
		301: "Generic S3 error: Error performing PUT ",
	} {
		f.Log = nil
		f.Before = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "why")
			return true
		}
		err := s.Put(t.Context(), "k", nil)
		var refused *BucketError
		if !errors.As(err, &refused) || refused.Status != status || !strings.HasPrefix(err.Error(), want) || len(f.Requests()) != 1 {
			t.Errorf("%d: %v after %d requests", status, err, len(f.Requests()))
		}
	}
	if _, err := s.DeletePrefix(t.Context(), "p/"); err == nil ||
		!strings.HasPrefix(err.Error(), "Generic S3 error: Error performing list request: Error performing GET ") {
		t.Errorf("DeletePrefix: %v", err)
	}
	f.Before = nil
	var missing *NotFoundError
	if _, err := s.Get(t.Context(), "no"); !errors.As(err, &missing) || err.Error() != "File not found: no" {
		t.Errorf("Get: %v", err)
	}
	if err := s.CopyTo(t.Context(), "no", io.Discard); !errors.As(err, &missing) {
		t.Errorf("CopyTo: %v", err)
	}
	if _, err := s.Size(t.Context(), "no"); !errors.As(err, &missing) {
		t.Errorf("Size: %v", err)
	}
	if _, err := s.GetMany(t.Context(), []string{"no", "no"}); !errors.As(err, &missing) {
		t.Errorf("GetMany: %v", err)
	}
}

func TestS3ReadGoesOnAfterABreak(t *testing.T) {
	f := s3test.New(t)
	s, want := openFake(t, f), randomBytes(1<<20)
	f.Objects["k"] = want
	etag := `"e"`
	f.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Range") != "" {
			if etag != `"e"` {
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusPartialContent)
				return true
			}
			return false
		}
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(want)))
		_, _ = w.Write(want[:300_000])
		panic(http.ErrAbortHandler)
	}
	if got, err := s.Get(t.Context(), "k"); err != nil || !bytes.Equal(got, want) {
		t.Errorf("Get = %d bytes, %v", len(got), err)
	}
	if r := f.Headers[len(f.Headers)-1].Get("Range"); r != "bytes=300000-1048575" {
		t.Errorf("Range %q", r)
	}
	etag = `"other"`
	if _, err := s.Get(t.Context(), "k"); err == nil {
		t.Error("the parts of two objects were put together")
	}
}

func TestS3Cancelled(t *testing.T) {
	f := s3test.New(t)
	s := openFake(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	f.Before = func(http.ResponseWriter, *http.Request) bool { cancel(); return true }
	if _, err := s.Get(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Errorf("Get: %v", err)
	}
	if n := len(f.Requests()); n != 1 {
		t.Errorf("%d requests", n)
	}
}

func TestS3Keys(t *testing.T) {
	for key, want := range map[string]string{
		"a//b":   `Could not parse path: Path "a//b" contained empty path segment`,
		"/a/":    "",
		"a/../b": `Could not parse path: Error parsing Path "a/../b": Encountered illegal character sequence ".." whilst parsing path segment ".."`,
	} {
		_, err := objectPath(key)
		if got := fmt.Sprint(err); want != "" && got != want || want == "" && err != nil {
			t.Errorf("%q: %v, want %s", key, err, want)
		}
	}
	if got := escapePath("t/a%2Eb é~(1)"); got != "t/a%252Eb%20%C3%A9~%281%29" {
		t.Errorf("escapePath = %s", got)
	}
}

func TestS3DownloadURLNamesTheObject(t *testing.T) {
	s, _, err := newS3(settings(""), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"b/plain-bank/t.zip", "b/Express%20AI%20%E2%80%94%20Trial/t.zip", "b/team%2Enotes/t.zip"} {
		raw, err := s.DownloadURL(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host != "s3.us-east-1.amazonaws.com" || u.Path != "/bucket/"+key || u.Query().Get("X-Amz-Expires") != "3600" || u.Query().Get("X-Amz-Signature") == "" {
			t.Errorf("%s: %s", key, raw)
		}
	}
}

func TestS3Endpoint(t *testing.T) {
	for _, c := range []struct {
		own     string
		environ []string
		want    string
	}{
		{"", nil, "https://s3.us-east-1.amazonaws.com/bucket"},
		{"", []string{"AWS_DEFAULT_REGION=a", "AWS_REGION=b"}, "https://s3.b.amazonaws.com/bucket"},
		{"", []string{"AWS_VIRTUAL_HOSTED_STYLE_REQUEST=yes"}, "https://bucket.s3.us-east-1.amazonaws.com"},
		{"http://minio:9000/", nil, "http://minio:9000/bucket"},
		{"https://bucket.r2.dev", []string{"AWS_VIRTUAL_HOSTED_STYLE_REQUEST=true"}, "https://bucket.r2.dev"},
		{"https://own", []string{"AWS_ENDPOINT_URL=https://env"}, "https://own/bucket"},
		{"https://own", []string{"AWS_ENDPOINT_URL_S3=https://env"}, "https://env/bucket"},
		{"", []string{"AWS_ENDPOINT=http://env", "AWS_ALLOW_HTTP=1"}, "http://env/bucket"},
		{"", []string{"AWS_ENDPOINT=http://env"}, ""},
		{"nope", nil, ""},
		{"", []string{"AWS_ALLOW_HTTP=maybe"}, ""},
	} {
		s, _, err := newS3(settings(c.own), c.environ)
		if (err != nil) != (c.want == "") || err == nil && s.endpoint != c.want {
			t.Errorf("%q %v: %+v, %v, want %q", c.own, c.environ, s, err, c.want)
		}
	}
}

func TestS3Headers(t *testing.T) {
	f := s3test.New(t)
	last := func() http.Header { return f.Headers[len(f.Headers)-1] }
	s := openFake(t, f, "AWS_SESSION_TOKEN=tok", "AWS_SERVER_SIDE_ENCRYPTION=aws:kms", "AWS_SSE_KMS_KEY_ID=id", "AWS_REQUEST_PAYER=true", "AWS_UNSIGNED_PAYLOAD=true")
	if err := s.Put(t.Context(), "k", []byte("x")); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"X-Amz-Security-Token": "tok", "X-Amz-Server-Side-Encryption": "aws:kms",
		"X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id": "id", "X-Amz-Request-Payer": "requester", "X-Amz-Content-Sha256": "UNSIGNED-PAYLOAD", "Content-Type": ""} {
		if got := last().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	s = openFake(t, f, "AWS_SERVER_SIDE_ENCRYPTION=sse-c", "AWS_SSE_CUSTOMER_KEY_BASE64=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AWS_SKIP_SIGNATURE=true", "AWS_DISABLE_BULK_DELETE=true")
	if _, err := s.Get(t.Context(), "k"); err != nil {
		t.Fatal(err)
	}
	if last().Get("X-Amz-Server-Side-Encryption-Customer-Key-Md5") != "cLyPS3KoaSFGi/joRB3OUQ==" {
		t.Errorf("no customer key in a read: %v", last())
	}
	if last().Get("Authorization") != "" {
		t.Error("signed")
	}
	if err := s.Delete(t.Context(), "k"); err != nil || f.Log[len(f.Log)-1] != "DELETE /bucket/k" {
		t.Errorf("Delete: %v, %q", err, f.Log)
	}
}

func TestS3Credentials(t *testing.T) {
	const temporary = `{"AccessKeyId":"%s","SecretAccessKey":"s","Token":"t","Expiration":"2099-01-01T00:00:00Z","Code":"Success"}`
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/pod" && r.Header.Get("Authorization") == "jwt":
			_, _ = fmt.Fprintf(w, temporary, "POD")
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "600")
			_, _ = io.WriteString(w, "imds")
		case r.URL.Path == "/latest/meta-data/iam/security-credentials/" && r.Header.Get("X-Aws-Ec2-Metadata-Token") == "imds":
			_, _ = io.WriteString(w, "role")
		case strings.HasSuffix(r.URL.Path, "/role"):
			_, _ = fmt.Fprintf(w, temporary, "EC2")
		case r.Method == http.MethodPost:
			_ = r.ParseForm()
			if r.Form.Get("WebIdentityToken") == "jwt" && r.Form.Get("RoleArn") == "arn" && r.Form.Get("RoleSessionName") == "WebIdentitySession" {
				_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>WEB</AccessKeyId>`+
					`<SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials>`+
					`</AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
			}
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	web := []string{"AWS_WEB_IDENTITY_TOKEN_FILE=" + token, "AWS_ROLE_ARN=arn", "AWS_ENDPOINT_URL_STS=" + srv.URL}
	pod := []string{"AWS_CONTAINER_CREDENTIALS_FULL_URI=" + srv.URL + "/pod", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE=" + token}
	ec2 := []string{"AWS_METADATA_ENDPOINT=" + srv.URL, "AWS_PROFILE=ignored"}
	for _, c := range []struct {
		environ []string
		want    string
	}{
		{slices.Concat([]string{"AWS_ACCESS_KEY_ID=ENV", "AWS_SECRET_ACCESS_KEY=s"}, web, pod, ec2), "ENV"},
		{slices.Concat(web, pod, ec2), "WEB"},
		{slices.Concat(pod, ec2), "POD"},
		{ec2, "EC2"},
	} {
		cfg := settings("")
		cfg.FileStorageS3AccessKeyID, cfg.FileStorageS3SecretAccessKey = nil, nil
		s, _, err := newS3(cfg, c.environ)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.creds.Retrieve(t.Context()); err != nil || got.AccessKeyID != c.want {
			t.Errorf("%s: %s, %v", c.want, got.AccessKeyID, err)
		}
	}
}

func TestCheck(t *testing.T) {
	half, bare := settings(""), settings("")
	half.FileStorageS3SecretAccessKey, bare.FileStorageS3Bucket = nil, nil
	for want, cfg := range map[string]*config.StaticConfig{
		"":                        settings(""),
		"Missing SecretAccessKey": half,
		"HINDSIGHT_API_FILE_STORAGE_S3_BUCKET is required for S3 storage":                bare,
		"Unknown storage type: ftp. Supported: 'native', 's3', 'gcs', 'azure'. External": {FileStorageType: "ftp"},
	} {
		if _, err := Check(cfg, nil); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	if w, err := Check(settings(""), []string{"AWS_PROXY_URL=http://p"}); err != nil || len(w) != 1 {
		t.Errorf("warnings %q, %v", w, err)
	}
}
