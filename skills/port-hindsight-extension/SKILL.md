---
name: port-hindsight-extension
description: Port a Hindsight extension (a Python class named by a HINDSIGHT_API_..._EXTENSION setting) to a Go plugin for hindsight-go-port, with its tests. Use when someone wants their TenantExtension, OperationValidatorExtension, LLMRequestExtension, MemoryDefenseExtension, HttpExtension or MCPExtension to work on the Go server.
---

# Port a Hindsight extension to Go

The Go server cannot load Python. The class becomes a Go package that is compiled into the server.

## 1. Look before you write

1. Find the settings of the running server: `HINDSIGHT_API_*_EXTENSION=module:Class`, all variables with the same prefix, and
   `HINDSIGHT_API_EXTENSION_PASSTHROUGH_HEADERS`.
2. Read the whole class, its base classes and its tests. List every method it overrides and every external thing it touches.
3. **Is a plugin needed at all?** `static-keys-tenant`, `supabase-tenant`, `bank-llm-routing`, `ApiKeyTenantExtension` and
   `MemoryDefenseRegexExtension` are built in under the same settings. A validator that only returns fixed tag scopes per key
   is the setting `hindsight_go_port:KeyRights`.
4. **Stop and tell the user** when the class needs something that has no counterpart (see the end). Do not leave out a check
   silently: a missing check in a sign-in or a validator is a security hole.

## 2. Write the package

A directory with a `go.mod` and one package: `go mod init …`, and once the import below is written, `go mod tidy`. `go doc -all
github.com/nkopylov/hindsight-go-port/plugin` is the reference. Read the comments of each method you write.

```go
func init() { plugin.RegisterOperationValidator("mycompany", New) }

func New(s plugin.Settings) (plugin.OperationValidator, error) { … } // refuse wrong settings here
```

You may register the Python name itself (`"my_ext.module:MyClass"`): then the server's settings stay as they are.

| Python | Go |
|---|---|
| `__init__(self, config)`, `config["key"]` | the constructor, `s["key"]` |
| `on_startup`, `on_shutdown` | `Start(ctx, host)`, `Stop(ctx)` |
| `self.context.get_memory_engine()` | `host.Client()`: the server's HTTP API in the process; pass on the caller's `Authorization` |
| `self.context.run_migration(schema)` | `host.Migrate(ctx, schema)` |
| own tables | `host.Database()`, in a schema of your own |
| `request_context.api_key`, `.tenant_id`, `.api_key_id` | `By.APIKey`, `By.TenantID`, `By.KeyID` |
| `request_context.extra_headers["x-foo"]` | `By.Headers["x-foo"]` |
| `request_context.internal` | `By.Internal` |
| an attribute the sign-in put on the context | `Caller.Data`, then `By.Data.(yourType)` |

**`TenantExtension`** → `Tenant`

| Python | Go |
|---|---|
| `authenticate`, `authenticate_mcp` | `Authenticate`; `r.MCP` tells them apart |
| `TenantContext(schema_name=…)` | `Caller{Schema: …}` |
| `raise AuthenticationError(reason)` | `return plugin.Caller{}, plugin.Refuse(reason)`; any other error is a 500 |
| `list_tenants` | `Tenants` |
| `get_tenant_config` | `Config` (`TenantConfig`) |
| `get_allowed_config_fields` | `ConfigFields` (`TenantConfigFields`) |

**`OperationValidatorExtension`** → `OperationValidator`. Embed `plugin.AllowAll`.

| Python | Go |
|---|---|
| `ValidationResult.accept()` | `return nil` |
| `ValidationResult.reject(reason, status_code=402)` | `return &plugin.Rejection{Reason: reason, Status: 402}` |
| `ValidationResult.reject(reason)` | `return plugin.Reject(reason)` (403) |
| `reject(reason, retry=True)` | `Rejection{…, Retry: true}`, for a page's candidate only |
| `accept_with(contents=…, tags=…)` | change the fields of the request: `r.Items`, `r.Tags`, `r.TagGroups` |
| `resolve_tag_scope`, `resolve_write_tag_scope` | `ReadScope`, `WriteScope`; `TagGroupLeaf(tags=[a, b], match="any_strict")` is `plugin.AnyOf(a, b)` |
| `MemoryReview(keep=False)`, `MemoryReview(tags=…)` | `Review{Drop: true}`, `Review{Tags: …}` |
| `filter_bank_list`, `filter_knowledge_bank_list` | the same names in camel case, with the ids of the banks only |
| all others | the same name in camel case: `validate_bank_write` is `ValidateBankWrite`, `on_retain_complete` is `OnRetainComplete` |

**The others:** `LLMRequestExtension.resolve` → `LLMRequest.Resolve`; `MemoryDefenseExtension.screen` →
`MemoryDefense.Screen`; `HttpExtension.get_router` → `HTTP.Routes`, `get_root_router` → `RootHTTP.RootRoutes`;
`MCPExtension.register_tools` → `MCP.Tools`, with the JSON schema of the arguments written out.

## 3. Traps

- **`None` and empty.** For `WriteScope` and `ConfigFields`, `nil` is "no limit" and an empty list is "nothing". For `ReadScope` **both mean
  "no limit"**, in Hindsight too: a Python class that returns `[]` for a caller without rights lets them read everything. Tell
  the user, and return a `Rejection` there instead.
- **`None` becomes `""`** in `By.TenantID`, `By.KeyID` and other strings: look at every `is None`, and at every f-string that a `None` may reach.
- **Match strings as Python does.** `len(text)` counts characters: use `utf8.RuneCountInString`. `strip()` and `\w` cover more than ASCII;
  `casefold()` is `cases.Fold()` and `unicodedata.normalize` is `norm.NFKC`, both in `golang.org/x/text`.
- **Compare secrets** with `subtle.ConstantTimeCompare`: instead of looking a key up in a map, go through all of them. Never put a key into an error, a log line or `KeyID`.
- **`print`** becomes `slog`, which goes to the server's log.
- **Methods run at the same time.** What asyncio kept in order needs a mutex or an atomic.
- **A deny must stay a deny.** Look at every `except`: does the Python code let the caller in or keep them out? Keep that.
- **Background work.** A retain in the background asks twice: for the request, and as `By.Internal` when it runs. A class that charges or counts
  must look at `By.Internal`, as it did in Python.
- Differences of the server itself: the `RunConsolidation`, `SetBankMission`, `UpdateBankDisposition` and `GetEntityState` operations
  never occur. A new mental model is not read back through `ValidateMentalModelGet`, and neither is one that is queued for a refresh.
  `ValidateBankRead`, `ValidateBankWrite` and the model hooks are not asked about the server's own work. HTTP routes of a plugin are not signed in.

## 4. Port the tests, then prove it

1. **Port every test** of the Python class to `go test`. Constructor and methods are ordinary Go: call them with
   `plugin.Settings{…}` and request values. A test you cannot port goes into the report with the reason.
2. **Write the refusals first.** For each rule: one test that is let through and one that is refused, with status and reason.
3. **Compare both implementations** when the Python one still runs: a table of inputs, the answers of the Python class saved
   as JSON, and a Go test that reads them.
4. **Build and check:**
   ```sh
   go vet ./... && go test -race ./...
   go run github.com/nkopylov/hindsight-go-port/cmd/hindsight-build@latest --with . -o bin
   bin/hindsight-api check-config        # with the server's settings
   ```
5. **Run it** against an empty test database, never the real one, and send the requests that matter: one allowed, one refused, one
   without a key, one over MCP (`initialize` first; a refused tool call is an HTTP 200 with the error in it). No model is
   needed: `HINDSIGHT_API_LLM_PROVIDER=none`, `HINDSIGHT_API_RERANKER_PROVIDER=rrf`, and a small fake `/v1/embeddings` server.

Report: what was ported, how each rule was checked, and everything that behaves differently or is missing.

## No counterpart

`ModelCallExtension`; a model provider named by a class path; `MEMORIES`, `FILE_STORAGE` and knowledge bank store extensions; ingestion
strategies; `extra_bank_tables` and `alembic_version_locations` (create your tables in `Start`, back them up yourself);
`bank_list_scope` and `knowledge_bank_list_scope` (nothing is lost when they return `None`, else use `FilterBankList`); `validate_consolidate` and `on_consolidate_complete`, which
Hindsight 1.4.1 declares and never calls; `request_context.retry_count` and `.user_initiated`.
