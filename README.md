# Aster Server (`aster-server`)

Go backend engine, PostgreSQL baseline schema, OpenAPI contract (`api/openapi.yaml`), and architecture guard (`docs/arch/`) for **Aster**.

## Start the complete backend

Run from this checkout with Docker Compose v2 and BuildKit. No other Aster
repository, local Go installation, environment file or setup script is required.

```bash
docker compose up -d --build
docker compose ps -a
curl -fsS http://localhost:18080/healthz
curl -fsS -H 'Host: localhost:18080' http://localhost:18081/healthz
```

Wait for both gateways to become healthy. The [default stack](compose.yaml)
runs 16 services and five setup jobs. Follow the [first login guide](docs/compose.md#首次登录)
to set the local administrator password. Use `docker compose down` to keep all
volumes. See the [migration and media guide](docs/compose.md) for the deployment
order. The host commands below are for separate development.

## 服务分层架构

[![默认 Compose 架构图，展示业务网关与 OpenAPI 网关如何分流到五个领域服务，以及身份鉴权、服务发现、后台任务与数据存储的关系](docs/arch/service-architecture.svg)](docs/arch/service-architecture.svg)

[领域服务](docs/services.md)的主要依赖方向为 `server → service → biz` 和 `data → biz`，[Wire](cmd/project/wire.go) 将仓储实现注入业务用例。

## Go layout

Read the [development guidelines](AGENTS.md) for layer boundaries, domain ownership, infrastructure references and change-specific checks.

The Go module is `github.com/AsterLabsHQ/aster-server`. It follows the
[Kratos layout](https://github.com/go-kratos/kratos-layout) and uses Google Wire
for compile-time dependency injection. [Versioned Protobuf services](docs/arch/proto-contracts.md) supply the HTTP bindings for all five domains. The server embeds [OpenAPI 3.1](api/openapi.yaml).

| Path | Responsibility |
| --- | --- |
| [api](api) | Versioned HTTP contract, embedded specification and generated permissions |
| [cmd/server](cmd/server) | Executable entry point and the [Kratos app injector](cmd/server/wire.go) |
| [Independent HTTP commands](docs/services.md) | Five services and two independent external gateway commands, each with its own Wire injector |
| [cmd/internal/cli](cmd/internal/cli) | Parse commands, check database readiness and dispatch the requested operation |
| [configs](configs) and [internal/conf](internal/conf) | Example environment and validated, role-specific configuration |
| [internal/server](internal/server) | Kratos lifecycle, HTTP listener, middleware, routes and [worker coordination](internal/server/worker) |
| [internal/service](internal/service) | Request decoding, caller adaptation, use-case invocation and response encoding |
| [internal/biz](internal/biz) | Bounded contexts, models, policies, use cases and repository interfaces |
| [internal/data](internal/data) | Repository implementations, read models, transactions, migrations and external clients |
| [pkg/jobrunner](pkg/jobrunner) and [pkg/telemetry](pkg/telemetry) | Queue polling, shutdown and instrumentation |
| [test/testworld](test/testworld) and [tools](tools) | Integration fixtures, architecture checks and [benchmarks](tools/bench) |

Follow a plan draft through the [HTTP adapter](internal/service/planning/record_plan_draft.go),
[publication use case](internal/biz/planning/scheduling_usecase.go) and
[transaction adapter](internal/data/planning/scheduling.go). The
[architecture guard](docs/arch/architecture-guard.md) checks dependency direction
and table ownership. The [context map](docs/arch/context-map.md) describes
cross-context operations.

## Dependency injection

Each layer exports its own `ProviderSet`. [Data](internal/data/data.go) binds
repositories to business interfaces, [biz](internal/biz/biz.go) provides use
cases, [service](internal/service/service.go) adapts callers, and
[server](internal/server/providers.go) builds the HTTP server.
[cmd/server/wire.go](cmd/server/wire.go) builds the command runner and the Kratos app.
The [logger provider](cmd/internal/cli/log.go) uses Kratos v3 `log.NewLogger`
with a JSON handler. The CLI, HTTP middleware and Kratos share one
`*slog.Logger`. Command errors are logged to stderr even if configuration fails.
[CLI injectors](cmd/internal/cli/wire.go) select dependencies for resources,
standalone workers and operator commands. Commands using PostgreSQL share a single pool
and transaction manager within each process. The [application](internal/server/app.go) stops inline
workers before the command closes the pool.

Keep `cmd/server` limited to `main.go`, `wire.go` and `wire_gen.go`.
Every executable under `cmd` has its own `wire.go` and generated `wire_gen.go`.
Run `make wire` to regenerate all injectors, including the [CLI](cmd/internal/cli/wire_gen.go).
After route or permission changes, run `go generate ./internal/server` to update
the [permission catalog](api/permissions.md). Verify the [external gateway projection](docs/services.md#网关版本更新).
Commit the affected generated files.
Run `make check-wire` to detect stale generated code. The Go tool dependency in [go.mod](go.mod)
pins the generator. A normal build uses the generated code directly.

## Run locally

For a host process, use a separately managed PostgreSQL 17 instance accessible
from the host. The default stack keeps its database private. Complete
[database initialization](#database-initialization) once. In the server checkout,
copy [configs/server.env.example](configs/server.env.example) to `.env.local`
if you do not already have local settings. Set `ONES_DATABASE_URL` to the
provisioned runtime connection string. Quote it for your shell.

```bash
set -a
. ./.env.local
set +a
go run -mod=readonly ./cmd/server serve
```

Check `curl -fsS http://127.0.0.1:8080/healthz` in a second terminal.
The OpenAPI document is served at `/open/v1/openapi.yaml`. The account center is
at `/open/v1/account`. The full web client lives in `aster-web`.
Build the existing CLI with `go build -mod=readonly -o bin/ones ./cmd/server`.
The binary accepts `ones serve`, `ones migrate` and the worker commands.

## Run separate HTTP services

Run `make build-services` to build the existing CLI plus `identity`, `project`,
`workitem`, `planning` and `insights`. Run `make fetch-gateways` to build the pinned public
`aster-gateway/kratos` executables `business-gateway` and `openapi-gateway` in
`bin/`. See the [service startup guide](docs/services.md) for local commands,
upstream addresses, gateway credentials and worker placement. The business
gateway defaults to port 8080 and the installation API gateway to port 8081.
Use the same canonical tenant Host on both. Run `ones run-workflow-jobs`
separately in this mode.

Set `ONES_DISCOVERY_MODE` on the split backends to select how resource services
reach identity. See the [startup guide](docs/services.md) and [example settings](configs/server.env.example).

| Mode | Identity discovery |
| --- | --- |
| `static` (default) | Use `ONES_IDENTITY_URL` for HTTP requests. |
| `dynamic` | Register and discover instances through Nacos. Compose uses this mode for all five backends and both gateways. |
| `k8s` | Watch EndpointSlices for Service `identity` in `ONES_DISCOVERY_NAMESPACE`. Grant the four callers [namespaced access](deploy/helm/aster-server/templates/services.yaml). The [Helm chart](docs/kubernetes.md) sets it up. |

Both `dynamic` and `k8s` use [Identity.Authenticate](https://github.com/AsterLabsHQ/aster-proto/blob/a26e57acb0b03d3358582e7e94220597fb87baaa/business/support/identity/v1/identity.proto)
with the existing RPC certificates. Backends ignore service URL settings in these modes.
Use `k8s` for discovery testing only until the backend and gateway mTLS rollout is verified.

## Quick Commands

```bash
make check-proto      # Verify imported bindings and the published OpenAPI baseline
make wire             # Regenerate injectors after provider changes
make check-wire       # Verify the generated code without rewriting it
make fmt-check        # Verify gofmt with active Go toolchain
make vet              # Run go vet
make lint             # Run pinned staticcheck (U1000 via tools.mod)
make docs-check       # Verify docs hygiene & live relative links
make check-contracts  # Verify OpenAPI routes, permissions & CLI catalogs
make archmap          # Generate architecture reports from the working tree
make check-arch       # Verify reports, layered imports and table write ownership
make check-schema     # Verify template0 double empty-DB baseline, 50 function bodies & runtime role
make test-unit        # Fast non-DB unit tests
make test-all         # Full isolated PostgreSQL 17 regression + skip guard + all gates
make docker-build     # Build pinned-digest multi-stage runtime image (uid=10001)
```

### Search benchmarks

Use a disposable PostgreSQL 17 cluster. Set `PGHOST`, `PGPORT` and `PGUSER` for
the same cluster, with local authentication configured for both `createdb`
and the Go driver. From the repository root, run this in Bash. Create the
database once, then reuse it for runs with isolated schemas.

```bash
set -eo pipefail
createdb -T template0 ones_search_bench
export ONES_SEARCH_BENCH_DATABASE_URL='dbname=ones_search_bench'
go test -mod=readonly -count=1 -timeout=2h -v ./internal/server \
  -run '^Test(GlobalSearchRoughPerformance|GlobalSearchUnauthorizedIsolationAndPinyin|SearchWriteCost|SearchUpdateWriteCost)OnPostgres$' |
  awk '{ print } /^--- PASS:/ { passed++ } /^--- SKIP:/ { skipped++ }
       END { if (skipped || passed != 4) exit 1 }'
```

The verbose output includes `search_benchmark_read`, `search_benchmark_isolation`,
`search_write_cost` and `search_update_write_cost`. The command fails if any
requested test skips or the four tests do not all pass.

## Architecture Single Source of Truth

[Ownership rules](tools/archmap/sql_ownership.go) assign every application table to one domain.
Run `make archmap` to generate the [SQL inventory](docs/arch/table-ownership.yaml) and related reports from the working tree.
`make check-arch` runs `go run -mod=readonly ./cmd/archmap -check` and the [architecture guards](tools/archguard).
See [SQL ownership](docs/arch/architecture-guard.md#sql-所有权) for the independent checks on database effects.

[Contract imports and checks](docs/arch/proto-contracts.md) describe how to pin the public aster-proto module. The server imports its messages and Kratos bindings directly. Run `make check-proto check-contracts` and keep [the embedded HTTP reference](api/openapi.yaml) in source control. The optional document environment supports `make check-openapi` for byte-level comparison and `make openapi` to rebuild the YAML from the verified module.

## Database Initialization

**Stop all API and worker processes, migrate, provision every login, then start.**
Use the same release for all four steps. See the [Compose procedure](docs/compose.md#停机保留卷和迁移)
or [Helm procedure](docs/kubernetes.md#停机与发布) for managed deployments.

Run `ones migrate` as the schema owner on PostgreSQL 17. Set
`ONES_MIGRATION_SCHEMA` to the existing target schema (default `public`) and
use the same name for `app_schema` below and the runtime search path. See the
[installer and ledger contract](docs/arch/architecture-guard.md#迁移账本与运行授权)
for the baseline, rerun checks and database rebuild conditions.

Create unprivileged LOGIN roles with distinct credentials, CONNECT and no
memberships. With `psql` connected as the migration owner to the same
database, provision each login in its own transaction.

```bash
for role in aster_runtime aster_{identity,project,workitem,planning,insights,relay}_runtime; do
  psql -X -v ON_ERROR_STOP=1 -v app_schema=public -v runtime_role="$role" \
    -f deploy/postgres/provision-runtime.sql || exit 1
done
```

Use the [login assigned to each process](docs/services.md#本机启动) in
`ONES_DATABASE_URL`. Configure [Kafka](docs/services.md#kafka-连接) for the relay.
If provisioning fails, keep all processes stopped until it succeeds.
See the [grant inventory](docs/arch/architecture-guard.md#服务数据库授权)
and [Compose accounts](docs/compose.md#数据库账号与授权).

## File uploads

Configure a private S3-compatible bucket for `ones serve` and run
`ones run-file-jobs` separately against the same database and bucket. See the
[file storage guide](docs/attachment-storage.md) for deployment settings,
multipart uploads, project quotas and lifecycle rules.

## Public Authentication Limits

Password sign-in and password setup use in-process rate limits by source IP and
normalized login. A password setup request charges the login from its validated
invitation.

The source defaults to the direct TCP peer. Set `ONES_AUTH_TRUSTED_PROXY_CIDRS`
on `aster-server` to a comma-separated list of trusted IPv4/IPv6 proxy networks.
With Docker Compose, pass it in the server service's `environment` section of
the deployment override. Leave it empty for direct connections. Use the proxy's
dedicated address or network and configure the edge nginx to overwrite
`X-Forwarded-For` with the connection's client address.

Only a trusted direct peer activates `X-Forwarded-For`. The server reads from
right to left and uses the first address outside the trusted networks. An absent
header or an unreadable hop before that address falls back to the direct peer.
The server does not read other forwarding headers for authentication limits.

## Organization Addresses

Set `ONES_TENANT_ADDRESS_MODE` to `single` (the default) or `subdomain`.
Set `ONES_PRIMARY_DOMAIN` to the public Host, including a nondefault port
in single mode. The development default is `localhost`. Single mode uses
one organization, initialized with `create-tenant`. Subdomain mode uses
`account.<primary-domain>` and `<slug>.<primary-domain>` over HTTPS.
Configure DNS and TLS for those addresses and preserve the original Host.
When a trusted direct peer from `ONES_AUTH_TRUSTED_PROXY_CIDRS` sends
`X-Forwarded-Host`, it must match the preserved Host. Configure the proxy
to overwrite or clear any inbound `X-Forwarded-Host`.

Runtime credential issuance and rotation require HTTPS and secure session
cookies. A TLS terminator in `ONES_AUTH_TRUSTED_PROXY_CIDRS` must overwrite
`X-Forwarded-Proto` with the original client scheme and send a single
`https` value for HTTPS requests. The server ignores this header from
untrusted peers. Plain HTTP development mode cannot issue runtime secrets.

Human organization administrators manage runtimes and existing agent members
through the [Agent Administration API](api/openapi.yaml). For mutations, send
the organization session cookie, matching `Origin`, current CSRF token and
a fresh `Idempotency-Key`. Retry the same request with the same key. A lost
issuance response can be recovered only by rotating the credential with a
new key and the current revision. Store the secret on the intended runtime
only. Revocation is permanent.

Organization password sign-in accepts a personal contact or the organization's
managed login. Platform calendar writes use the separate account center session
at `/open/v1/account`. Initialize with
`ones create-tenant SLUG NAME --owner-login LOGIN --owner-name NAME` or
`--owner-email EMAIL` in place of the managed login. Use
`ones create-platform-admin EMAIL NAME` for the platform administrator.
`ones issue-password-setup` accepts `--tenant TENANT --member MEMBER`,
`--email EMAIL`, or `--phone PHONE` and prints a canonical setup link.
`ones set-account-contact USER_ID --email EMAIL` (or `--phone PHONE`)
records a verified personal login identifier. Setup links are secrets.

`ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE` continues to define the link path
and placeholders. Delivery uses the target organization's canonical origin.

## Related Repositories

- Web client: [AsterLabsHQ/aster-web](https://github.com/AsterLabsHQ/aster-web)
- [AsterLabsHQ/aster-infra](https://github.com/AsterLabsHQ/aster-infra) covers optional operations, observability and cross-repository acceptance.
