# Aster Server (`aster-server`)

Go backend engine, PostgreSQL baseline schema, OpenAPI contract (`api/openapi.yaml`), and architecture guard (`docs/arch/`) for **Aster**.

## Quick Commands

```bash
make fmt-check        # Verify gofmt with active Go toolchain
make vet              # Run go vet
make lint             # Run pinned staticcheck (U1000 via tools.mod)
make docs-check       # Verify docs hygiene & live relative links
make check-contracts  # Verify OpenAPI routes, permissions & CLI catalogs
make check-arch       # Verify layered imports & table write ownership
make check-schema     # Verify template0 double empty-DB baseline, 61 function bodies & runtime role
make test-unit        # Fast non-DB unit tests
make test-all         # Full isolated PostgreSQL 17 regression + skip guard + all gates
make docker-build     # Build pinned-digest multi-stage runtime image (uid=10001)
```

## Architecture Single Source of Truth

- Frozen domain & SQL inventory: `docs/arch/table-ownership.yaml` (verified via `go run -mod=readonly ./cmd/archmap -check`)
- Architecture guard: `internal/archguard` (enforced via `make check-arch`)
- HTTP contract: `api/openapi.yaml` (enforced via `make check-contracts`)

## Database Initialization

Run `ones migrate` against an empty PostgreSQL 17 database using the schema owner
connection, then apply `deploy/postgres/provision-runtime.sql` to grant the
runtime role its privileges. The command loads the single `0001_baseline.sql`
and may be rerun against the same baseline. When the baseline changes, initialize
a fresh development database and regenerate any needed development data.

## Public Authentication Limits

Password sign-in and password setup use in-process rate limits for both the
direct TCP peer (`http.Request.RemoteAddr`) and the normalized login. A password
setup request charges the login from its validated invitation.
`Forwarded`, `X-Forwarded-For`, `X-Real-IP`, and other forwarding headers are ignored.
Clients connecting through the same reverse proxy share its source IP budget.

## Related Repositories

- Web client: [AsterLabsHQ/aster-web](https://github.com/AsterLabsHQ/aster-web)
- Compose stack, observability, acceptance & cross-cutting docs: [AsterLabsHQ/aster-infra](https://github.com/AsterLabsHQ/aster-infra)
