//go:build integration

package filestore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := os.Getenv("HS_PG_URL")
	if dsn == "" {
		t.Skip("HS_PG_URL is not set")
	}
	ctx := context.Background()
	p, err := pool.Open(ctx, pool.Options{URL: dsn, MinSize: 1, MaxSize: 4, CommandTimeout: time.Minute, AcquireTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	for _, sql := range []string{"DROP SCHEMA IF EXISTS filestore CASCADE", "CREATE SCHEMA filestore",
		"CREATE TABLE filestore.file_storage (storage_key text PRIMARY KEY, data bytea NOT NULL)"} {
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	return New(p, fq.Names{Configured: "filestore"}, "native", time.Second), dsn
}

func randomBytes(n int) []byte {
	r := rand.NewChaCha8([32]byte{1})
	b := make([]byte, n)
	_, _ = r.Read(b)
	return b
}

func rows(t *testing.T, s *Store) (n int) {
	t.Helper()
	ctx := context.Background()
	if err := s.with(ctx, func(c *pool.Conn) error {
		return c.QueryRow(ctx, "SELECT count(*) FROM filestore.file_storage").Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRoundTrip(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	for _, size := range []int{0, 5, chunkSize - 1, chunkSize, chunkSize + 1, 2*chunkSize + 7} {
		want := randomBytes(size)
		for name, put := range map[string]func() error{
			"put":    func() error { return s.Put(ctx, "k", want) },
			"stream": func() error { return s.PutStream(ctx, "k", iotest.HalfReader(bytes.NewReader(want))) },
		} {
			if err := put(); err != nil {
				t.Fatalf("%s %d: %v", name, size, err)
			}
			got, err := s.Get(ctx, "k")
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s %d: Get = %d bytes, %v", name, size, len(got), err)
			}
			var b bytes.Buffer
			if err := s.CopyTo(ctx, "k", &b); err != nil || !bytes.Equal(b.Bytes(), want) {
				t.Errorf("%s %d: CopyTo = %d bytes, %v", name, size, b.Len(), err)
			}
			if n, err := s.Size(ctx, "k"); err != nil || n != int64(size) {
				t.Errorf("%s %d: Size = %d, %v", name, size, n, err)
			}
		}
	}
	if err := s.Put(ctx, "k", []byte("small")); err != nil {
		t.Fatal(err)
	}
	if n := rows(t, s); n != 1 {
		t.Errorf("%d rows after a chunked file was replaced, want 1", n)
	}
}

func TestMissingAndDelete(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	var missing *NotFoundError
	if _, err := s.Get(ctx, "no"); !errors.As(err, &missing) {
		t.Errorf("Get: %v", err)
	}
	if err := s.CopyTo(ctx, "no", io.Discard); !errors.As(err, &missing) {
		t.Errorf("CopyTo: %v", err)
	}
	if _, err := s.Size(ctx, "no"); !errors.As(err, &missing) {
		t.Errorf("Size: %v", err)
	}
	if err := s.Delete(ctx, "no"); err != nil {
		t.Errorf("Delete: %v", err)
	}
	big := randomBytes(chunkSize + 1)
	for _, k := range []string{"a_b/1", "a_b/2", "axb/1"} {
		if err := s.PutStream(ctx, k, bytes.NewReader(big)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ctx, "a_b/2"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DeletePrefix(ctx, "a_b/"); err != nil || n != 3 {
		t.Errorf("DeletePrefix = %d, %v, want 3", n, err)
	}
	if n := rows(t, s); n != 3 {
		t.Errorf("%d rows left, want the 3 of axb/1", n)
	}
}

func TestFailedStreamLeavesNothing(t *testing.T) {
	s, _ := open(t)
	broken := io.MultiReader(bytes.NewReader(randomBytes(2*chunkSize)), iotest.ErrReader(errors.New("broken")))
	if err := s.PutStream(context.Background(), "k", broken); err == nil {
		t.Fatal("no error")
	}
	if n := rows(t, s); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

// TestExchangeWithPython reads with each side what the other one wrote.
func TestExchangeWithPython(t *testing.T) {
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		t.Skip("HS_REF_PY is not set")
	}
	s, dsn := open(t)
	ctx := context.Background()
	want := randomBytes(2*chunkSize + 7)
	if err := s.PutStream(ctx, "go", bytes.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	const script = `
import asyncio, sys, asyncpg
from hindsight_api.engine.storage.postgresql import PostgreSQLFileStorage
async def main():
    pool = await asyncpg.create_pool(sys.argv[1], min_size=1, max_size=2)
    s = PostgreSQLFileStorage(lambda: pool, schema="filestore")
    data = await s.retrieve("go")
    assert await s.get_size("go") == len(data)
    async def parts():
        for i in range(0, len(data), 1000003):
            yield data[i:i + 1000003]
    await s.store_stream("py", parts())
    manifests = [bytes(r["data"]) for r in await pool.fetch("SELECT data FROM filestore.file_storage WHERE storage_key IN ('go', 'py')")]
    assert manifests[0] == manifests[1], manifests
    await pool.close()
asyncio.run(main())
`
	if out, err := exec.Command(py, "-I", "-c", script, dsn).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got, err := s.Get(ctx, "py"); err != nil || !bytes.Equal(got, want) {
		t.Errorf("Get = %d bytes, %v", len(got), err)
	}
}
