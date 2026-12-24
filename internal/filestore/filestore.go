// Package filestore keeps the files of the banks: in Postgres, S3, Google Cloud Storage or Azure, in the layout of Hindsight's
// engine/storage.
package filestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

const chunkSize = 4 << 20

var manifestSignature = []byte("HINDSIGHT_STORAGE_CHUNK_MANIFEST_V1\n")

// NotFoundError is a key without a file.
type NotFoundError struct{ Key string }

func (e *NotFoundError) Error() string { return "File not found: " + e.Key }

type manifest struct {
	Format     string `json:"format"`
	Chunks     int    `json:"chunks"`
	TotalBytes int64  `json:"total_bytes"`
	ChunkSize  int    `json:"chunk_size"`
}

// Store reads and writes files. A key without a file is a *NotFoundError, except to Delete.
type Store interface {
	Put(ctx context.Context, key string, data []byte) error
	PutStream(ctx context.Context, key string, r io.Reader) error
	Get(ctx context.Context, key string) ([]byte, error)
	GetMany(ctx context.Context, keys []string) (map[string][]byte, error)
	CopyTo(ctx context.Context, key string, w io.Writer) error
	Size(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	DeletePrefix(ctx context.Context, prefix string) (int64, error)
	// DownloadURL is where a client gets the file: a path of this server or an address that needs no key of it.
	DownloadURL(ctx context.Context, key string) (string, error)
}

// Open returns the store the settings and the variables of the process ask for. If there is none, every call on it
// fails with the reason; Check tells it before.
func Open(cfg *config.StaticConfig, p *pool.Pool, names fq.Names) Store {
	db := New(p, names, time.Duration(cfg.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	b, warnings, err := newBucket(cfg, os.Environ())
	for _, w := range warnings {
		slog.Warn(w)
	}
	if b != nil {
		slog.Info(fmt.Sprintf("Initialized %s file storage: bucket=%s, endpoint=%s", b.Storage, b.name, b.endpoint))
		return b
	}
	db.unusable = err
	return db
}

func newBucket(cfg *config.StaticConfig, environ []string) (*Bucket, []string, error) {
	switch cfg.FileStorageType {
	case "native":
		return nil, nil, nil
	case "s3":
		if s, warnings, err := newS3(cfg, environ); err != nil {
			return nil, warnings, err
		} else {
			return &s.Bucket, warnings, nil
		}
	case "gcs":
		if g, warnings, err := newGCS(cfg, environ); err != nil {
			return nil, warnings, err
		} else {
			return &g.Bucket, warnings, nil
		}
	case "azure":
		if a, warnings, err := newAzure(cfg, environ); err != nil {
			return nil, warnings, err
		} else {
			return &a.Bucket, warnings, nil
		}
	}
	return nil, nil, unknownType(cfg.FileStorageType)
}

// OpenBucket returns the bucket the settings and the variables in environ name, nil if the files are in Postgres. It
// sends no request.
func OpenBucket(cfg *config.StaticConfig, environ []string) (*Bucket, error) {
	b, _, err := newBucket(cfg, environ)
	return b, err
}

// Check is why the server cannot start with these settings, and a warning for each variable that has no effect.
func Check(cfg *config.StaticConfig, environ []string) (warnings []string, err error) {
	_, warnings, err = newBucket(cfg, environ)
	return warnings, err
}

func unknownType(t string) error {
	return fmt.Errorf("Unknown storage type: %s. Supported: 'native', 's3', 'gcs', 'azure'. "+ //nolint:staticcheck // Hindsight's text
		"External backends load through HINDSIGHT_API_FILE_STORAGE_EXTENSION.", t)
}

// Postgres keeps the files of the tenant schema in the context in its file_storage table: one row per file, or 4 MiB
// chunk rows and a manifest row.
type Postgres struct {
	pool        *pool.Pool
	names       fq.Names
	slowAcquire time.Duration
	unusable    error // fails every call
}

// New returns the files of the database.
func New(p *pool.Pool, names fq.Names, slowAcquire time.Duration) *Postgres {
	return &Postgres{pool: p, names: names, slowAcquire: slowAcquire}
}

// DownloadURL is the download route of this server, which asks for its key.
func (s *Postgres) DownloadURL(_ context.Context, key string) (string, error) {
	return "/v1/default/files/download/" + strings.ReplaceAll(key, "%", "%25"), s.unusable
}

func chunkKey(key string, i int) string { return fmt.Sprintf("%s#chunk=%06d", key, i) }

func (s *Postgres) table(ctx context.Context) string { return s.names.Table(ctx, "file_storage") }

func (s *Postgres) with(ctx context.Context, fn func(c *pool.Conn) error) error {
	if s.unusable != nil {
		return s.unusable
	}
	c, err := s.pool.AcquireWithRetry(ctx, s.slowAcquire)
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c)
}

// binary sends and reads bytea as it is; an unprepared statement would carry it as hex text.
func binary(c *pool.Conn) tx.Prepared { return c.Prepared(pgx.QueryExecModeExec) }

func (s *Postgres) upsert(ctx context.Context, c *pool.Conn, key string, data []byte) error {
	if data == nil {
		data = []byte{}
	}
	_, err := binary(c).Exec(ctx, "INSERT INTO "+s.table(ctx)+" (storage_key, data) VALUES ($1, $2) "+
		"ON CONFLICT (storage_key) DO UPDATE SET data = EXCLUDED.data", key, data)
	return err
}

func parseManifest(ctx context.Context, key string, data []byte) *manifest {
	rest, ok := bytes.CutPrefix(data, manifestSignature)
	if !ok {
		return nil
	}
	m := manifest{Chunks: -1, TotalBytes: -1}
	if err := json.Unmarshal(rest, &m); err != nil || m.Chunks < 0 || m.TotalBytes < 0 {
		slog.WarnContext(ctx, "Unparseable chunk manifest at "+key+"; treating it as a plain file")
		return nil
	}
	return &m
}

// probe is the length of the key's row and, for a chunked file, its manifest.
func (s *Postgres) probe(ctx context.Context, c *pool.Conn, key string) (int64, *manifest, error) {
	var length int64
	var head []byte
	err := c.QueryRow(ctx, "SELECT length(data), substring(data from 1 for $2) FROM "+s.table(ctx)+" WHERE storage_key = $1",
		key, len(manifestSignature)).Scan(&length, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, &NotFoundError{Key: key}
	}
	if err != nil || !bytes.Equal(head, manifestSignature) {
		return length, nil, err
	}
	var data []byte
	if err := binary(c).QueryRow(ctx, "SELECT data FROM "+s.table(ctx)+" WHERE storage_key = $1", key).Scan(&data); err != nil {
		return 0, nil, err
	}
	return length, parseManifest(ctx, key, data), nil
}

// drop deletes the chunk rows of key and, unless keepKey, its own row. It reports whether key existed.
func (s *Postgres) drop(ctx context.Context, c *pool.Conn, key string, keepKey bool) (bool, error) {
	_, m, err := s.probe(ctx, c, key)
	var missing *NotFoundError
	if errors.As(err, &missing) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var keys []string
	if !keepKey {
		keys = append(keys, key)
	}
	if m != nil {
		for i := range m.Chunks {
			keys = append(keys, chunkKey(key, i))
		}
	}
	if len(keys) > 0 {
		_, err = c.Exec(ctx, "DELETE FROM "+s.table(ctx)+" WHERE storage_key = ANY($1)", keys)
	}
	return true, err
}

// Put stores data under key, replacing what was there.
func (s *Postgres) Put(ctx context.Context, key string, data []byte) error {
	return s.with(ctx, func(c *pool.Conn) error {
		if _, err := s.drop(ctx, c, key, true); err != nil {
			return err
		}
		return s.upsert(ctx, c, key, data)
	})
}

// fill appends to buf what r yields until buf holds size bytes; an io.EOF before that is returned with what there was.
// The buffer grows with the content and never past size.
func fill(buf []byte, r io.Reader, size int) ([]byte, error) {
	for len(buf) < size {
		if len(buf) == cap(buf) {
			room := max(64<<10, 4*cap(buf))
			if known, ok := r.(interface{ Len() int }); ok {
				room = len(buf) + known.Len() + 1 // one more, to meet the end without growing again
			}
			buf = append(make([]byte, 0, min(size, room)), buf...)
		}
		n, err := r.Read(buf[len(buf):min(size, cap(buf))])
		buf = buf[:len(buf)+n]
		if err != nil && len(buf) < size {
			return buf, err
		}
	}
	return buf, nil
}

// PutStream stores what r yields, holding one chunk in memory and no connection while r is read.
func (s *Postgres) PutStream(ctx context.Context, key string, r io.Reader) (err error) {
	if err := s.with(ctx, func(c *pool.Conn) error {
		_, err := s.drop(ctx, c, key, true)
		return err
	}); err != nil {
		return err
	}
	chunks := 0
	defer func() {
		if err == nil {
			return
		}
		keys := []string{key}
		for i := range chunks + 1 {
			keys = append(keys, chunkKey(key, i))
		}
		clean := context.WithoutCancel(ctx)
		if cerr := s.with(clean, func(c *pool.Conn) error {
			_, err := c.Exec(clean, "DELETE FROM "+s.table(clean)+" WHERE storage_key = ANY($1)", keys)
			return err
		}); cerr != nil {
			slog.WarnContext(ctx, "Failed to clean up partially stored stream "+key+": "+cerr.Error())
		}
	}()
	put := func(k string, data []byte) error {
		return s.with(ctx, func(c *pool.Conn) error { return s.upsert(ctx, c, k, data) })
	}
	var buf []byte
	var total int64
	for {
		var rerr error
		buf, rerr = fill(buf[:0], r, chunkSize)
		last := errors.Is(rerr, io.EOF)
		if rerr != nil && !last {
			return rerr
		}
		if last && chunks == 0 {
			return put(key, buf)
		}
		if len(buf) > 0 {
			if err := put(chunkKey(key, chunks), buf); err != nil {
				return err
			}
			chunks++
			total += int64(len(buf))
		}
		if last {
			break
		}
	}
	m, err := json.Marshal(manifest{Format: "chunked_v1", Chunks: chunks, TotalBytes: total, ChunkSize: chunkSize})
	if err != nil {
		return err
	}
	return put(key, append(bytes.Clone(manifestSignature), m...))
}

// Get is the whole file.
func (s *Postgres) Get(ctx context.Context, key string) ([]byte, error) {
	var data []byte
	err := s.with(ctx, func(c *pool.Conn) error {
		return binary(c).QueryRow(ctx, "SELECT data FROM "+s.table(ctx)+" WHERE storage_key = $1", key).Scan(&data)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &NotFoundError{Key: key}
	}
	if err != nil || !bytes.HasPrefix(data, manifestSignature) {
		return data, err
	}
	var b bytes.Buffer
	if err := s.CopyTo(ctx, key, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// GetMany is every key's file, read in one statement; a chunked one is then put together by Get.
func (s *Postgres) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	found := map[string][]byte{}
	if len(keys) == 0 {
		return found, nil
	}
	err := s.with(ctx, func(c *pool.Conn) error {
		rows, err := binary(c).Query(ctx, "SELECT storage_key, data FROM "+s.table(ctx)+" WHERE storage_key = ANY($1)", keys)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var data []byte
			if err := rows.Scan(&key, &data); err != nil {
				return err
			}
			found[key] = data
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		data, ok := found[key]
		if !ok {
			return nil, &NotFoundError{Key: key}
		}
		if bytes.HasPrefix(data, manifestSignature) {
			if found[key], err = s.Get(ctx, key); err != nil {
				return nil, err
			}
		}
	}
	return found, nil
}

// CopyTo writes the file to w at most 4 MiB at a time. A missing key is a *NotFoundError before
// the first write.
func (s *Postgres) CopyTo(ctx context.Context, key string, w io.Writer) error {
	var length int64
	var m *manifest
	if err := s.with(ctx, func(c *pool.Conn) (err error) {
		length, m, err = s.probe(ctx, c, key)
		return err
	}); err != nil {
		return err
	}
	part := func(missing, sql string, args ...any) error {
		var data []byte
		err := s.with(ctx, func(c *pool.Conn) error { return binary(c).QueryRow(ctx, sql, args...).Scan(&data) })
		if errors.Is(err, pgx.ErrNoRows) {
			return &NotFoundError{Key: missing}
		}
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if m != nil {
		for i := range m.Chunks {
			k := chunkKey(key, i)
			if err := part(k, "SELECT data FROM "+s.table(ctx)+" WHERE storage_key = $1", k); err != nil {
				return err
			}
		}
		return nil
	}
	for off := int64(0); off < length; off += chunkSize {
		if err := part(key, "SELECT substring(data from $2::int for $3::int) FROM "+s.table(ctx)+" WHERE storage_key = $1",
			key, off+1, chunkSize); err != nil {
			return err
		}
	}
	return nil
}

// Size is the file's length in bytes.
func (s *Postgres) Size(ctx context.Context, key string) (int64, error) {
	var size int64
	err := s.with(ctx, func(c *pool.Conn) error {
		n, m, err := s.probe(ctx, c, key)
		if m != nil {
			n = m.TotalBytes
		}
		size = n
		return err
	})
	return size, err
}

// Delete removes the file; a missing one is logged.
func (s *Postgres) Delete(ctx context.Context, key string) error {
	return s.with(ctx, func(c *pool.Conn) error {
		found, err := s.drop(ctx, c, key, false)
		if err == nil && !found {
			slog.WarnContext(ctx, "Attempted to delete non-existent file: "+key)
		}
		return err
	})
}

// DeletePrefix removes every row whose key starts with prefix and counts them.
func (s *Postgres) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	var n int64
	err := s.with(ctx, func(c *pool.Conn) (err error) {
		n, err = c.RowsAffected(ctx, "DELETE FROM "+s.table(ctx)+" WHERE storage_key LIKE $1 ESCAPE '!'", like.Escape(prefix)+"%")
		return err
	})
	return n, err
}
