// Package filestore keeps files in the file_storage table, in the layout of Hindsight's
// PostgreSQLFileStorage: one row per file, or 4 MiB chunk rows and a manifest row.
package filestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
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

// Store reads and writes the files of the tenant schema in the context.
type Store struct {
	pool        *pool.Pool
	names       fq.Names
	storageType string
	slowAcquire time.Duration
}

// New returns the store; every call on it fails if storageType is not "native", the only one here.
func New(p *pool.Pool, names fq.Names, storageType string, slowAcquire time.Duration) *Store {
	return &Store{pool: p, names: names, storageType: storageType, slowAcquire: slowAcquire}
}

func chunkKey(key string, i int) string { return fmt.Sprintf("%s#chunk=%06d", key, i) }

func (s *Store) table(ctx context.Context) string { return s.names.Table(ctx, "file_storage") }

func (s *Store) with(ctx context.Context, fn func(c *pool.Conn) error) error {
	if s.storageType != "native" {
		return fmt.Errorf("file storage %q is not supported by this server: only native (Postgres) is", s.storageType)
	}
	c, err := s.pool.AcquireWithRetry(ctx, s.slowAcquire)
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c)
}

func (s *Store) upsert(ctx context.Context, c *pool.Conn, key string, data []byte) error {
	if data == nil {
		data = []byte{}
	}
	_, err := c.Exec(ctx, "INSERT INTO "+s.table(ctx)+" (storage_key, data) VALUES ($1, $2) "+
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
func (s *Store) probe(ctx context.Context, c *pool.Conn, key string) (int64, *manifest, error) {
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
	if err := c.QueryRow(ctx, "SELECT data FROM "+s.table(ctx)+" WHERE storage_key = $1", key).Scan(&data); err != nil {
		return 0, nil, err
	}
	return length, parseManifest(ctx, key, data), nil
}

// drop deletes the chunk rows of key and, unless keepKey, its own row. It reports whether key existed.
func (s *Store) drop(ctx context.Context, c *pool.Conn, key string, keepKey bool) (bool, error) {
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
func (s *Store) Put(ctx context.Context, key string, data []byte) error {
	return s.with(ctx, func(c *pool.Conn) error {
		if _, err := s.drop(ctx, c, key, true); err != nil {
			return err
		}
		return s.upsert(ctx, c, key, data)
	})
}

// PutStream stores what r yields, holding one chunk in memory and no connection while r is read.
func (s *Store) PutStream(ctx context.Context, key string, r io.Reader) (err error) {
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
	buf := make([]byte, chunkSize)
	var total int64
	for {
		n, rerr := io.ReadFull(r, buf)
		last := errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF)
		if rerr != nil && !last {
			return rerr
		}
		if last && chunks == 0 {
			return put(key, buf[:n])
		}
		if n > 0 {
			if err := put(chunkKey(key, chunks), buf[:n]); err != nil {
				return err
			}
			chunks++
			total += int64(n)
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
func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	var data []byte
	err := s.with(ctx, func(c *pool.Conn) error {
		return c.QueryRow(ctx, "SELECT data FROM "+s.table(ctx)+" WHERE storage_key = $1", key).Scan(&data)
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
func (s *Store) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	found := map[string][]byte{}
	if len(keys) == 0 {
		return found, nil
	}
	err := s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, "SELECT storage_key, data FROM "+s.table(ctx)+" WHERE storage_key = ANY($1)", keys)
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
func (s *Store) CopyTo(ctx context.Context, key string, w io.Writer) error {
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
		err := s.with(ctx, func(c *pool.Conn) error { return c.QueryRow(ctx, sql, args...).Scan(&data) })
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
func (s *Store) Size(ctx context.Context, key string) (int64, error) {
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
func (s *Store) Delete(ctx context.Context, key string) error {
	return s.with(ctx, func(c *pool.Conn) error {
		found, err := s.drop(ctx, c, key, false)
		if err == nil && !found {
			slog.WarnContext(ctx, "Attempted to delete non-existent file: "+key)
		}
		return err
	})
}

// DeletePrefix removes every row whose key starts with prefix and counts them.
func (s *Store) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	var n int64
	err := s.with(ctx, func(c *pool.Conn) (err error) {
		n, err = c.RowsAffected(ctx, "DELETE FROM "+s.table(ctx)+" WHERE storage_key LIKE $1 ESCAPE '!'", like.Escape(prefix)+"%")
		return err
	})
	return n, err
}
