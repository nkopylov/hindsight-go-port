// Package plugin is how one's own code runs inside the server. A plugin is a Go package that registers itself:
//
//	func init() { plugin.RegisterTenant("mycompany", New) }
//
//	func New(s plugin.Settings) (plugin.Tenant, error) { ... }
//
// It is compiled in, by hindsight-build or by a main package of one's own, and switched on by the setting that names a
// Python class in Hindsight:
//
//	HINDSIGHT_API_TENANT_EXTENSION=mycompany
//	HINDSIGHT_API_TENANT_REGION=eu            # Settings["region"]
//
// A plugin may also have the methods of Starter and Stopper. Every method can be called concurrently.
package plugin

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Settings are the variables that share the prefix of the plugin's own (HINDSIGHT_API_TENANT_ and so on), without the
// prefix and in lower case.
type Settings map[string]string

// Starter is a plugin with work to do before the first request, once the database is migrated. An error stops the server.
type Starter interface {
	Start(ctx context.Context, h Host) error
}

// Stopper is a plugin with something to close when the server stops.
type Stopper interface {
	Stop(ctx context.Context) error
}

// Host is the server a plugin runs in.
type Host interface {
	// Client calls this server's own HTTP API in the process, without the network: any URL reaches it, such as
	// http://hindsight/v1/default/banks. Requests are signed in like those of any client.
	Client() *http.Client
	// Database is the server's connection pool. Name the schema in every statement, and keep tables of your own in a schema of
	// your own: the server does not start when it finds an unknown table in one of its schemas.
	Database() *pgxpool.Pool
	// Migrate creates a schema or brings it up to date. Requests of a tenant do that by themselves.
	Migrate(ctx context.Context, schema string) error
}

// Request is who asks.
type Request struct {
	// APIKey is what the client sent as its bearer token, "" without one.
	APIKey string
	// Headers are those that HINDSIGHT_API_EXTENSION_PASSTHROUGH_HEADERS names, by their names in lower case. One that
	// came more than once is left out.
	Headers map[string]string
	// MCP is a request to the MCP endpoint.
	MCP bool
}
