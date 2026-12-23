package banks

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// KeySegment encodes a name as exactly one storage key segment, injectively: everything but
// ASCII letters, digits, '_', '-' and '~' is percent-encoded, '.' included.
func KeySegment(value string) string {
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
	return "tenants/" + KeySegment(schema) + "/banks/" + KeySegment(bankID) + "/"
}

func (s *Service) bankStoragePrefix(ctx context.Context, bankID string) string {
	return StoragePrefix(s.e.Names.Schema(ctx), bankID)
}

// DeleteFilesQuietly removes stored files whose rows are already gone: every key under the
// prefixes, then each key. Failures are logged, never returned.
func (s *Service) DeleteFilesQuietly(ctx context.Context, keys, prefixes []string) {
	for _, p := range prefixes {
		if _, err := s.e.Files.DeletePrefix(ctx, p); err != nil {
			slog.WarnContext(ctx, "Could not delete stored files under "+p+"; rows are gone: "+err.Error())
		}
	}
	for _, k := range keys {
		if err := s.e.Files.Delete(ctx, k); err != nil {
			slog.WarnContext(ctx, "Could not delete stored file "+k+"; row is gone: "+err.Error())
		}
	}
}
