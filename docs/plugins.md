# Plugins: your own code in the server

Hindsight loads extensions: Python classes that sign callers in, choose the model, check operations or add routes and
tools. A Go program cannot load Python, so here an extension is a Go package that is compiled into your own copy of the
server. The settings that switch it on have the same names.

You need this only for code of your own. [Keys per user](getting-started.md#a-key-per-user),
[rights by tags](getting-started.md#rights-by-tags), [Supabase sign-in](getting-started.md#sign-in-with-supabase),
[a model per bank](getting-started.md#a-model-or-key-per-bank) and
[memory defense](getting-started.md#keep-secrets-out-of-memories) are in the ordinary server already.

## An example

A quota: users on the free plan may store no more than a set length of text per request. Two files in a new directory `quota`:

`go.mod`

```
module example.com/quota

go 1.26
```

`quota.go`

```go
package quota

import (
	"context"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/plugin"
)

func init() { plugin.RegisterOperationValidator("quota", New) }

type quota struct {
	plugin.AllowAll // everything this plugin does not write itself
	max             int
}

func New(s plugin.Settings) (plugin.OperationValidator, error) {
	max, err := strconv.Atoi(s["max_characters"])
	return &quota{max: max}, err
}

func (q *quota) ValidateRetain(_ context.Context, r *plugin.RetainRequest) error {
	n := 0
	for _, item := range r.Items {
		n += len([]rune(item.Content))
	}
	if n > q.max {
		return &plugin.Rejection{Reason: "too much text for the free plan", Status: 402}
	}
	return nil
}
```

Build the server with it. This needs Go 1.26 or newer, and no C compiler:

```sh
go run github.com/nkopylov/hindsight-go-port/cmd/hindsight-build@latest --with ./quota -o bin
```

`bin` now has `hindsight-api` and `hindsight-admin`. Switch the plugin on by its name:

```sh
HINDSIGHT_API_OPERATION_VALIDATOR_EXTENSION=quota
HINDSIGHT_API_OPERATION_VALIDATOR_MAX_CHARACTERS=20000   # Settings["max_characters"]
```

In your own module, run `go mod tidy` after adding the import if you want to test the package by itself.

`bin/hindsight-api check-config` tells whether the server knows the plugin and accepts its settings. A name that is not compiled in stops
the start, so a server never runs without a check you count on.

`--with` takes a directory or a published package with a version (`--with github.com/mycompany/hs-quota@v1.2.0`), and can be repeated.
`--server v0.13.1` picks the version of the server; keep it fixed in a build script.

### In a container

```dockerfile
FROM golang:1.26 AS build
COPY quota /src/quota
RUN CGO_ENABLED=0 go run github.com/nkopylov/hindsight-go-port/cmd/hindsight-build@v0.13.1 --with /src/quota -o /out

FROM ghcr.io/nkopylov/hindsight-go-port:0.13.1
COPY --from=build /out/ /usr/local/bin/
```

## What a plugin can do

| Setting `HINDSIGHT_API_…` | Interface | What for |
|---|---|---|
| `TENANT_EXTENSION` | `Tenant` | who a caller is and in which database schema their memories are; optionally settings per tenant (`TenantConfig`) and which of them a caller may change (`TenantConfigFields`) |
| `OPERATION_VALIDATOR_EXTENSION` | `OperationValidator` | allow, refuse or change operations; limit what a caller reads and writes by tags; review memories before they are stored; count usage |
| `LLM_REQUEST_EXTENSION` | `LLMRequest` | the model, key and headers of every model call |
| `MEMORY_DEFENSE_EXTENSION` | `MemoryDefense` | block or redact text before it is stored |
| `HTTP_EXTENSION` | `HTTP` | routes below `/ext`, or elsewhere with `RootHTTP` |
| `MCP_EXTENSION` | `MCP` | more MCP tools |

Each setting takes one plugin. A plugin can fill several of them. The reference is the package documentation:
`go doc -all github.com/nkopylov/hindsight-go-port/plugin`.

- **At the start** the server calls `Start(ctx, host)` if the plugin has it, and `Stop(ctx)` at the end. `host` gives the
  server's own API without the network, and the database pool.
- **Tables of your own** belong in a schema of your own. The server does not start when it finds an unknown table among its
  own.
- **Request headers** reach a plugin only when `HINDSIGHT_API_EXTENSION_PASSTHROUGH_HEADERS` names them.
- **Give separate workers the same build and settings.** A worker asks the validator too, for work in the background.
- **A plugin has all rights of the server**: the database, the model keys and every memory. Compile in only code you trust.
- Methods run at the same time for many requests, and most delay the request that waits for them. The metric
  `hindsight_validator_phase_duration_seconds` shows how long a validator takes.

## Move a Python extension

[`skills/port-hindsight-extension`](../skills/port-hindsight-extension/SKILL.md) is a skill for coding agents such as Claude Code: it
has the table of Python names and their Go counterparts, the differences to look out for, and a way to check the
result. Copy the directory to `.claude/skills/` of your project and ask the agent to port your class. It reads well for people too.

What has no counterpart here:

- **`MODEL_CALL_EXTENSION`** (a record of every model call): use [tracing](getting-started.md#tracing) or the table of model
  requests.
- **A model provider of your own** (a class path in `LLM_PROVIDER`): put it behind an OpenAI-compatible endpoint.
- **Stores and ingestion strategies** (`MEMORIES_EXTENSION`, `FILE_STORAGE_EXTENSION`, `KB_STORE_EXTENSION`, `KB_INGEST_STRATEGIES`).
- **Tables of an extension in the backup, and its database migrations** (`extra_bank_tables`, `alembic_version_locations`): create your tables in
  `Start` and back them up yourself.
