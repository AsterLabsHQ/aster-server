# Contributing to Aster Server

## Branch & PR Discipline

1. Never develop directly on `master`. Open a short-lived branch (`feat/...`, `fix/...`, `refactor/...`, `chore/...`, `docs/...`).
2. Keep equivalence refactors, schema/SQL changes, and performance tuning in separate commits.
3. Every PR must pass `CI Gate (Required Status Check)` before merge.

## Architecture & Contract Guardrails

- **Table ownership**: All table write ownership is registered in [`docs/arch/table-ownership.yaml`](docs/arch/table-ownership.yaml) and enforced automatically by `make check-arch`.
- **Frozen inventory**: Verify frozen baseline reproducibility via `go run -mod=readonly ./cmd/archmap -check`.
- **HTTP & CLI contracts**: `api/openapi.yaml` is the single source of truth; enforced by `make check-contracts`.
- **No silent test skips**: `make test-all` parses `go test -json` and fails on any unexpected top-level or subtest skip.
- **No personal emails or secrets**: Configure git with your GitHub noreply email and never commit credentials.

## Local Pre-PR Checklist

```bash
make fmt-check
make docs-check
make vet
make lint
make check-contracts
make check-arch
make test-unit
```