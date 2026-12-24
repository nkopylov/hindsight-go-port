# Security

## Reporting a vulnerability

Report it privately through
[GitHub security advisories](https://github.com/nkopylov/hindsight-go-port/security/advisories/new),
not in a public issue. Include the version or commit, the request that shows the problem, and its
impact. Leave out real memory content and keys.

You get an answer within 7 days. A fix is released before the advisory is published.

If the same problem exists in the Python original, report it to
[Hindsight](https://github.com/hindsightai/hindsight/security) as well: the port follows its
behaviour, and both should be fixed together.

## Supported versions

Only the latest commit of `main` gets fixes.

## Scope

In scope: the server (`cmd/hindsight-api`), the front proxy (`cmd/hsfront`), the admin CLI and the
deploy kit under `deploy/`.

Out of scope: the test harness and tools (`cmd/hs*` other than `hsfront`, `tools/`, `scripts/`),
which are meant to run on a developer's machine against test data.

## Deployment notes

- The server stores whatever it is sent, and sends memory content to the configured LLM and
  embedding providers. Choose those providers with that in mind.
- A [plugin](docs/plugins.md) has all rights of the server: the database, the model keys and every memory. Compile in
  only code you trust.
- The API is open by default, as in the original. On a server reachable from a network you do not
  control, set `HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension`
  and `HINDSIGHT_API_TENANT_API_KEY`, or give [each user a key](docs/getting-started.md#a-key-per-user).
  People who share a bank can have [rights by tags](docs/getting-started.md#rights-by-tags).
