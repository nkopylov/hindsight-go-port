//go:build integration

package filestore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// realS3 is a bucket on the S3 server at HS_S3_URL with these keys, for example
//
//	docker run -e AWS_ACCESS_KEY_ID=test_access_key -e AWS_SECRET_ACCESS_KEY=test_secret_key chrislusf/seaweedfs mini
func realS3(t *testing.T, secret string) (*S3, string) {
	t.Helper()
	endpoint := os.Getenv("HS_S3_URL")
	if endpoint == "" {
		t.Skip("HS_S3_URL is not set")
	}
	bucket, id := "hs-test", "test_access_key"
	s, _, err := newS3(&config.StaticConfig{FileStorageS3Bucket: &bucket, FileStorageS3Endpoint: &endpoint,
		FileStorageS3AccessKeyID: &id, FileStorageS3SecretAccessKey: &secret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, endpoint
}

func TestRealS3(t *testing.T) {
	s, _ := realS3(t, "test_secret_key")
	ctx := t.Context()
	if _, err := s.DeletePrefix(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"go/a%2Eb/x y é+&=(1).txt", "go/plain"} {
		want := randomBytes(11 << 20)
		if err := s.PutStream(ctx, key, bytes.NewReader(want)); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %d bytes, %v", key, len(got), err)
		}
		u, err := s.DownloadURL(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK || !bytes.Equal(got, want) {
			t.Errorf("%s: %d with %d bytes", u, r.StatusCode, len(got))
		}
	}
	if err := s.Copy(ctx, "go/plain", "go/copy"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Size(ctx, "go/copy"); err != nil || n != 11<<20 {
		t.Errorf("copy: %d, %v", n, err)
	}
	if n, err := s.DeletePrefix(ctx, "go/"); err != nil || n != 3 {
		t.Errorf("DeletePrefix = %d, %v", n, err)
	}
	if err := s.Delete(ctx, "go/plain"); err != nil {
		t.Errorf("Delete of a missing key: %v", err)
	}
	wrong, _ := realS3(t, "wrong")
	var refused *BucketError
	if err := wrong.Put(ctx, "k", []byte("x")); !errors.As(err, &refused) || refused.Status != http.StatusForbidden ||
		!strings.HasPrefix(err.Error(), "The operation lacked the necessary privileges to complete for path k: Error performing PUT ") {
		t.Errorf("wrong key: %v", err)
	}
}

// TestS3ExchangeWithPython: each side reads, lists and deletes what the other one wrote, and the ETags, which tell how
// an object was uploaded, are the same.
func TestS3ExchangeWithPython(t *testing.T) {
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		t.Skip("HS_REF_PY is not set")
	}
	s, endpoint := realS3(t, "test_secret_key")
	ctx := t.Context()
	for _, prefix := range []string{"x-go/", "x-py/"} {
		if _, err := s.DeletePrefix(ctx, prefix); err != nil {
			t.Fatal(err)
		}
	}
	sizes := []int{0, 5, 5 << 20, 5<<20 + 1, 10<<20 - 1, 10 << 20, 20<<20 + 3}
	for _, n := range sizes {
		if err := s.Put(ctx, fmt.Sprintf("x-go/a%%2E b/put %d", n), randomBytes(n)); err != nil {
			t.Fatal(err)
		}
		if err := s.PutStream(ctx, fmt.Sprintf("x-go/a%%2E b/stream %d", n), bytes.NewReader(randomBytes(n))); err != nil {
			t.Fatal(err)
		}
	}
	const script = `
import asyncio, sys, obstore
from hindsight_api.engine.storage.s3 import S3FileStorage
async def main():
    s = S3FileStorage(bucket="hs-test", endpoint=sys.argv[1], access_key_id="test_access_key", secret_access_key="test_secret_key")
    names = [m["path"] for page in obstore.list(s._store, "x-go/") for m in page]
    assert len(names) == int(sys.argv[2]), names
    for name in names:
        data, key = await s.retrieve(name), name.replace("x-go/", "x-py/")
        assert await s.get_size(name) == len(data) == int(name.rsplit(" ", 1)[1])
        async def parts():
            for i in range(0, len(data), 1000003):
                yield data[i:i + 1000003]
        if "/put " in name:
            await s.store(data, key)
        else:
            await s.store_stream(key, parts())
        a, b = [await obstore.get_async(s._store, k) for k in (name, key)]
        assert a.meta["e_tag"] == b.meta["e_tag"] and a.attributes == b.attributes, (name, a.meta, b.meta, a.attributes, b.attributes)
    assert await s.delete_prefix("x-go/") == len(names)
asyncio.run(main())
`
	if out, err := exec.Command(py, "-I", "-c", script, endpoint, fmt.Sprint(2*len(sizes))).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := s.Size(ctx, "x-go/a%2E b/put 5"); err == nil {
		t.Error("Python deleted nothing")
	}
	for _, n := range sizes {
		for _, how := range []string{"put", "stream"} {
			got, err := s.Get(ctx, fmt.Sprintf("x-py/a%%2E b/%s %d", how, n))
			if err != nil || !bytes.Equal(got, randomBytes(n)) {
				t.Errorf("%s %d: %d bytes, %v", how, n, len(got), err)
			}
		}
	}
	if n, err := s.DeletePrefix(ctx, "x-py/"); err != nil || n != int64(2*len(sizes)) {
		t.Errorf("DeletePrefix = %d, %v", n, err)
	}
}
