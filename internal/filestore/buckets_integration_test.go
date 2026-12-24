//go:build integration

package filestore

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/filestore/azuretest"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
)

var newInRequest = regexp.MustCompile(`blockid=[^&]*|(boundary=)[^ ]*`)

// shape is a request without what is new in each one. The two clients escape names differently.
func shape(t *testing.T, line string, h http.Header, body []byte) string {
	t.Helper()
	method, target, _ := strings.Cut(line, " ")
	u, err := url.ParseRequestURI(target)
	if err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprintf("%s %s ?%s %d", method, u.Path, u.Query().Encode(), len(body))
	if u.Query().Get("comp") == "batch" || u.Query().Get("comp") == "blocklist" || method == "POST" {
		s = s[:strings.LastIndex(s, " ")] // written with other spaces
	}
	for _, name := range []string{"Content-Type", "Range", "X-Ms-Blob-Type", "X-Ms-Version"} {
		s += " | " + h.Get(name)
	}
	return newInRequest.ReplaceAllString(s, "$1")
}

// TestBucketsVsPython: Hindsight and this server make the same calls on the same container, send the same requests and
// read what the other one wrote. The servers are the ones of the tests, no emulator.
func TestBucketsVsPython(t *testing.T) {
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		t.Skip("HS_REF_PY is not set")
	}
	const script = `
import asyncio, os, sys
from hindsight_api.engine.storage.azure import AzureFileStorage
from hindsight_api.engine.storage.gcs import GCSFileStorage
e = os.environ
s = AzureFileStorage("bucket", "acct", e["HINDSIGHT_API_FILE_STORAGE_AZURE_ACCOUNT_KEY"]) if sys.argv[1] == "azure" else \
    GCSFileStorage(bucket="bucket", service_account_key=e["HINDSIGHT_API_FILE_STORAGE_GCS_SERVICE_ACCOUNT_KEY"])
async def main():
    for n in map(int, sys.argv[2:]):
        data = await s.retrieve(f"go/a%2E b/é {n}")
        assert data == b"x" * n and await s.get_size(f"go/a%2E b/é {n}") == n, n
        async def parts():
            for i in range(0, n, 1000003):
                yield data[i:i + 1000003]
        await s.store(data, f"py/a%2E b/é {n}")
        await s.store_stream(f"py/a%2E b/é stream {n}", parts())
    await s.delete(f"go/a%2E b/é 5")
    assert await s.delete_prefix("go/") == len(sys.argv) - 3
    print(await s.get_download_url("py/plain"))
asyncio.run(main())
`
	sizes := []int{0, 5, 5 << 20, 5<<20 + 1, 10<<20 - 1, 10 << 20, 20<<20 + 3}
	args := []string{"-I", "-c", script, ""}
	for _, n := range sizes {
		args = append(args, fmt.Sprint(n))
	}
	run := func(t *testing.T, kind string, b *Bucket, environ []string, put func(key, data string), took func() []string) (string, []string, []string) {
		for _, n := range sizes {
			put(fmt.Sprintf("go/a%%2E b/é %d", n), strings.Repeat("x", n))
			put(fmt.Sprintf("other/a%%2E b/é %d", n), strings.Repeat("x", n))
		}
		args[3] = kind
		cmd := exec.Command(py, args...)
		cmd.Env = append(os.Environ(), environ...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v\n%s\n%s", err, out, err.(*exec.ExitError).Stderr)
		}
		python := took()
		ctx := t.Context()
		for _, n := range sizes {
			for _, how := range []string{"", "stream "} {
				if got, err := b.Get(ctx, fmt.Sprintf("py/a%%2E b/é %s%d", how, n)); err != nil || !bytes.Equal(got, bytes.Repeat([]byte("x"), n)) {
					t.Errorf("%s%d: %d bytes, %v", how, n, len(got), err)
				}
			}
		}
		took()
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, n := range sizes {
			data, err := b.Get(ctx, fmt.Sprintf("other/a%%2E b/é %d", n))
			check(err)
			_, err = b.Size(ctx, fmt.Sprintf("other/a%%2E b/é %d", n))
			check(err)
			check(b.Put(ctx, fmt.Sprintf("py/a%%2E b/é %d", n), data))
			check(b.PutStream(ctx, fmt.Sprintf("py/a%%2E b/é stream %d", n), bytes.NewReader(data)))
		}
		check(b.Delete(ctx, "other/a%2E b/é 5"))
		if n, err := b.DeletePrefix(ctx, "other/"); err != nil || n != int64(len(sizes)-1) {
			t.Errorf("DeletePrefix = %d, %v", n, err)
		}
		return strings.TrimSpace(string(out)), python, took()
	}
	compare := func(t *testing.T, python, ours []string) {
		slices.Sort(python) // parts and deletes are sent at the same time
		for i := range ours {
			ours[i] = strings.ReplaceAll(strings.ReplaceAll(ours[i], "/other/", "/go/"), "prefix=other%2F", "prefix=go%2F")
		}
		slices.Sort(ours)
		if !slices.Equal(python, ours) {
			t.Errorf("requests of Hindsight:\n%s\nours:\n%s", strings.Join(python, "\n"), strings.Join(ours, "\n"))
		}
	}

	t.Run("gcs", func(t *testing.T) {
		key := s3test.ServiceAccount(t)
		f := s3test.New(t)
		g, _, err := newGCS(gcsSettings(key), f.GCSEnviron(""))
		if err != nil {
			t.Fatal(err)
		}
		link, python, ours := run(t, "gcs", &g.Bucket, f.GCSEnviron(key), f.Put, func() (lines []string) {
			log, headers, bodies := f.Take()
			for i, line := range log {
				lines = append(lines, shape(t, line, headers[i], bodies[i]))
				if !strings.HasPrefix(headers[i].Get("Authorization"), "Bearer ey") {
					t.Errorf("%s: not signed", line)
				}
			}
			return lines
		})
		compare(t, python, ours)
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse("20060102T150405Z", u.Query().Get("X-Goog-Date"))
		if err != nil {
			t.Fatal(err)
		}
		g.endpoint = "https://storage.googleapis.com/bucket" // obstore signs for this host whatever GOOGLE_BASE_URL says
		link = strings.Replace(link, f.URL, "https://storage.googleapis.com", 1)
		if got, err := g.signedURL(t.Context(), g.key, "py/plain", at); err != nil || got != link {
			t.Errorf("signed URL %s, %v\nHindsight's %s", got, err, link)
		}
	})
	t.Run("azure", func(t *testing.T) {
		a, f := openAzure(t, azuretest.Key)
		signed := func(r *http.Request) {
			want := r.Header.Get("Authorization")
			r.Header.Del("Authorization")
			if got := a.sharedKey(r); got != want {
				t.Errorf("%s %s: signature %s, want %s", r.Method, r.URL, got, want)
			}
		}
		link, python, ours := run(t, "azure", &a.Bucket, f.Environ(), f.Put, func() (lines []string) {
			log, headers, bodies := f.Take()
			for i, line := range log {
				h, body := headers[i], bodies[i]
				lines = append(lines, shape(t, line, h, body))
				method, target, _ := strings.Cut(line, " ")
				r, err := http.NewRequest(method, f.URL+target, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header = h.Clone()
				signed(r)
				boundary := azuretest.Boundary(h)
				if boundary == "" {
					continue
				}
				for parts := multipart.NewReader(bytes.NewReader(body), boundary); ; {
					part, err := parts.NextRawPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					one, err := http.ReadRequest(bufio.NewReader(part))
					if err != nil {
						t.Fatal(err)
					}
					signed(one)
					lines = append(lines, "in a batch: "+one.Method+" "+one.URL.Path+" "+part.Header.Get("Content-Id"))
				}
			}
			return lines
		})
		compare(t, python, ours)
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, u.Query().Get("st"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := url.Parse(a.signedURL("py/plain", at, a.key, nil))
		if err != nil || got.Path != u.Path || got.Query().Encode() != u.Query().Encode() {
			t.Errorf("signed URL %s, %v\nHindsight's %s", got, err, u)
		}
	})
}
