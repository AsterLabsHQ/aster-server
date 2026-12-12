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
make check-schema     # Verify template0 double empty-DB baseline, 62 function bodies & runtime role
make test-unit        # Fast non-DB unit tests
make test-all         # Full isolated PostgreSQL 17 regression + skip guard + all gates
make docker-build     # Build pinned-digest multi-stage runtime image (uid=10001)
```

## Architecture Single Source of Truth

- [Architecture and package boundaries](ARCHITECTURE.md)
- Current domain & SQL inventory: `docs/arch/table-ownership.yaml` (verified via `go run -mod=readonly ./cmd/archmap -check`)
- Architecture guard: `internal/tools/archguard` (enforced via `make check-arch`)
- HTTP contract: `api/openapi.yaml` (enforced via `make check-contracts`)

## Database Initialization

Run `ones migrate` against an empty PostgreSQL 17 database using the schema owner
connection, then apply `deploy/postgres/provision-runtime.sql` to grant the
runtime role its privileges. The command loads the single `0001_baseline.sql`
and may be rerun against the same baseline. When the baseline changes, initialize
a fresh development database and regenerate any needed development data.

## File uploads

Configure a private S3-compatible bucket for `ones serve` and run
`ones run-file-jobs` separately against the same database and bucket. See the
[file storage guide](docs/attachment-storage.md) for deployment settings,
multipart uploads, project quotas, lifecycle rules and the fresh database cutover.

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
- Compose stack, observability, acceptance & cross-cutting docs: [AsterLabsHQ/aster-infra](https://github.com/AsterLabsHQ/aster-infra)
