# Contributing to Aster Server

## Branch & PR Discipline

1. Never develop directly on `master`. Open a short-lived branch (`feat/...`, `fix/...`, `refactor/...`, `chore/...`, `docs/...`).
2. Keep equivalence refactors, schema/SQL changes, and performance tuning in separate commits.
3. Every PR must pass `CI Gate (Required Status Check)` before merge.

## Architecture & Contract Guardrails

- Assign each application table to exactly one domain in [the ownership rules](tools/archmap/sql_ownership.go). Run `make archmap` to generate the [table inventory](docs/arch/table-ownership.yaml) and related reports.
- Run `make check-arch` to verify the reports with `go run -mod=readonly ./cmd/archmap -check` and enforce [SQL ownership](docs/arch/architecture-guard.md#sql-所有权) and package boundaries.
- **HTTP & CLI contracts** use the [contract import workflow](docs/arch/proto-contracts.md) and `make check-contracts`. The server imports generated Go packages directly and embeds `api/openapi.yaml`.
- **No silent test skips**: `make test-all` parses `go test -json` and fails on any unexpected top-level or subtest skip.
- **No personal emails or secrets**: Configure git with your GitHub noreply email and never commit credentials.

## File naming

- Keep filenames short and clear. Avoid redundant directory or package names and unnecessary qualifiers.
- Every test file must match a source file in the same directory. Keep the full stem and insert only the language's test suffix before the extension. Go tests end in `_test.go`.
- Each source file may have at most one test file. If it exists, append new cases there. Never split tests by feature, scenario or type (unit, integration). Use test function names and subtests to distinguish them.
- Do not add extra labels or numbers to test filenames. For `user.go`, use only `user_test.go`. Both `user_integration_test.go` and `user_2_test.go` are invalid.

## Adding a use case

1. Define the domain values, rules and narrow repository interfaces in `internal/biz/<context>`. Test the decision paths with in-memory fakes.
2. Implement the interfaces under `internal/data/<context>`. Put read-only projections in `internal/data/query/<context>`. Keep transaction handles and SQL in the data layer.
3. Define messages and HTTP bindings in aster-proto. Pin the published module revision in go.mod and verify the imported bindings with `make check-proto`. Adapt requests in `internal/service/<context>` and associate the generated binding with its authorization policy in `internal/server`.
4. Register the constructors in each layer's `ProviderSet`. Bind concrete repositories to their business interfaces in `internal/data`. Keep [cmd/server/wire.go](cmd/server/wire.go) focused on the Kratos app. Give each executable in `cmd` a local `wire.go` and generated `wire_gen.go`. Keep the [CLI injectors](cmd/internal/cli/wire.go) for workers and operator commands. Run `make wire` and include the affected generated files in the same change. The architecture check discovers all executable packages.
5. Use the [document environment](docs/arch/proto-contracts.md) to run `make openapi` and `make check-openapi`. Review the resulting OpenAPI diff and the field numbers against the previous version. Run `go generate ./internal/server` after a route or permissions change to refresh the permission document. Follow the [gateway version procedure](docs/services.md#网关版本更新) for both gateway catalogs. Check the [dependency and ownership rules](docs/arch/architecture-guard.md) before adding a cross-context import.

## Local Pre-PR Checklist

```bash
make fmt-check
make docs-check
make vet
make lint
make check-proto check-gateways
make check-contracts
make check-arch
make test-unit
```