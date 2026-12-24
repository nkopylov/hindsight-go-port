package plugin

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
)

// Tenant decides who may use the server and in which database schema their memories are.
type Tenant interface {
	// Authenticate returns the caller of a request, or a *Refusal: any other error is answered as a failure of the
	// server.
	Authenticate(ctx context.Context, r Request) (Caller, error)
	// Tenants lists every schema with background work to do. It is asked again on every round of the worker.
	Tenants(ctx context.Context) ([]TenantSchema, error)
}

// TenantConfig is a Tenant that also has settings of its own for a caller. They lie between the server's settings and
// the bank's.
type TenantConfig interface {
	// Config names settings as the bank config API does, such as retain_extraction_mode. It is asked on every read of a
	// bank's settings, so keep it fast. After an error the server's settings apply.
	Config(ctx context.Context, c Caller) (map[string]any, error)
}

// TenantConfigFields is a Tenant that also limits which settings of a bank a caller may see and change.
type TenantConfigFields interface {
	// ConfigFields are the names of those settings; nil allows all and an empty list none.
	ConfigFields(ctx context.Context, c Caller, bank string) ([]string, error)
}

// Caller is who a request comes from.
type Caller struct {
	// Schema is the Postgres schema of the caller's memories. It is created before the first request that needs it.
	Schema string
	// TenantID and KeyID go into the audit log. Never put a key itself there.
	TenantID, KeyID string
	// Data is anything about the caller that an OperationValidator needs; the server does not look at it.
	Data any
}

// TenantSchema is the schema of one tenant. ID may be empty.
type TenantSchema struct{ Schema, ID string }

// Refusal is the answer 401 "Authentication failed: <reason>".
type Refusal struct {
	Reason string
	// Headers are added to the answer of an MCP endpoint, such as WWW-Authenticate.
	Headers map[string]string
}

func (r *Refusal) Error() string { return "Authentication failed: " + r.Reason }

// Refuse is a Refusal without headers.
func Refuse(reason string) error { return &Refusal{Reason: reason} }

// RegisterTenant adds a plugin for HINDSIGHT_API_TENANT_EXTENSION.
func RegisterTenant(name string, constructor func(Settings) (Tenant, error)) {
	pluginreg.Add(pluginreg.Tenant, name, constructor)
}
