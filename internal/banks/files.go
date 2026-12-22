package banks

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"log/slog"
	"strings"
)

// keySegment encodes a name as exactly one storage key segment, injectively: everything but
// ASCII letters, digits, '_', '-' and '~' is percent-encoded, '.' included.
func keySegment(value string) string {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// StoragePrefix is the key prefix of every file the bank stores in the tenant's schema.
func StoragePrefix(schema, bankID string) string {
	return "tenants/" + keySegment(schema) + "/banks/" + keySegment(bankID) + "/"
}

func (s *Service) bankStoragePrefix(ctx context.Context, bankID string) string {
	return StoragePrefix(s.e.Names.Schema(ctx), bankID)
}

func likePattern(prefix string) string {
	return like.Escape(prefix)
}

// DeleteFilesQuietly removes stored files whose rows are already gone: every key under the
// prefixes, then each key with its chunk rows. Failures are logged, never returned.
func (s *Service) DeleteFilesQuietly(ctx context.Context, keys, prefixes []string) {
	if s.e.Config.Static.FileStorageType != "native" {
		return
	}
	table := s.e.Names.Table(ctx, "file_storage")
	run := func(sql, what string, args ...any) {
		c, err := s.acquire(ctx)
		if err == nil {
			_, err = c.Exec(ctx, sql, args...)
			c.Release()
		}
		if err != nil {
			slog.WarnContext(ctx, what+": "+err.Error())
		}
	}
	for _, p := range prefixes {
		run("DELETE FROM "+table+" WHERE storage_key LIKE $1 ESCAPE '!'",
			"Could not delete stored files under "+p+"; rows are gone", likePattern(p)+"%")
	}
	for _, k := range keys {
		run("DELETE FROM "+table+" WHERE storage_key = $1 OR storage_key LIKE $2 ESCAPE '!'",
			"Could not delete stored file "+k+"; row is gone", k, likePattern(k+"#chunk=")+"%")
	}
}
