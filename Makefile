# Unified cross-platform engineering task entrypoint for Ones.
# Supports both PowerShell 7+ (pwsh) and Windows PowerShell 5.1 fallback.
# Override BACKEND_DIR when testing a worktree, e.g.:
#   make check-contracts BACKEND_DIR=backend-eng

BACKEND_DIR ?= .
PKG ?= ./internal/biz/authz
RUN ?=
DATABASE_URL ?=
TEST_DB_MODE ?=
STRICT_ARCH ?= 1
IMAGE_TAG ?= ones-backend:local

ifeq ($(OS),Windows_NT)
  PS := $(shell where pwsh >NUL 2>&1 && echo pwsh || echo powershell)
else
  PS := pwsh
endif

TASK_SCRIPT := scripts/task.ps1
COMMON_ARGS := -NoProfile -ExecutionPolicy Bypass -File $(TASK_SCRIPT) -BackendDir "$(BACKEND_DIR)"

.PHONY: help build-services check-proto openapi check-openapi wire check-wire fmt fmt-check vet lint lint-all docs-check check-contracts check-schema archmap check-arch test-unit test-pkg test-all bench-fast docker-build

help:
	@echo "Ones unified engineering targets:"
	@echo "  make build-services   Build ones and five HTTP services into bin/"
	@echo "  make fetch-gateways   Build pinned public gateway executables into bin/"
	@echo "  make check-gateways   Verify and test the independent pinned gateway module"
	@echo "  make check-proto      Verify imported protocols, registered handlers and OpenAPI"
	@echo "  make openapi          Export only OpenAPI from the verified Go module"
	@echo "  make check-openapi    Check the complete OpenAPI projection without writing"
	@echo "  make wire             Regenerate every cmd injector and the CLI worker graph"
	@echo "  make check-wire       Verify the generated injectors match their provider sets"
	@echo "  make fmt              Format Go files with active Go toolchain gofmt"
	@echo "  make fmt-check        Verify Go files are gofmt-clean"
	@echo "  make vet              Run go vet"
	@echo "  make lint             Run pinned staticcheck (U1000)"
	@echo "  make lint-all         Audit pinned staticcheck (all rules)"
	@echo "  make docs-check       Verify docs hygiene and relative links"
	@echo "  make check-contracts  Verify OpenAPI, routes, permission catalog, and process catalog"
	@echo "  make check-schema     Verify template0 double empty-DB baseline load, structural fingerprint, 62 function bodies, audit SQL, and provision-runtime.sql"
	@echo "  make archmap          Generate ownership, lock, coupling, and database grant reports"
	@echo "  make check-arch       Verify generated reports, package dependencies, and SQL ownership"
	@echo "  make test-unit        Run fast non-DB Go unit tests"
	@echo "  make test-pkg         Run package tests against Postgres (PKG=./internal/... RUN=Regex)"
	@echo "  make test-all         Run full isolated Postgres regression + skip guard + vet + lint + contracts + arch"
	@echo "  make bench-fast       Run S-scale fast performance benchmark against ones_bench"
	@echo "  make docker-build     Build multi-stage backend Docker image (deploy/docker/backend.Dockerfile)"

build-services:
	go -C "$(BACKEND_DIR)" build -mod=readonly -o bin/ones ./cmd/server
	go -C "$(BACKEND_DIR)" build -mod=readonly -o bin/ ./cmd/identity ./cmd/project ./cmd/workitem ./cmd/planning ./cmd/insights

check-proto:
	go -C "$(BACKEND_DIR)" test -count=1 -mod=readonly -run '^Test(Proto|OpenAPI|BackendRoutePartition|GatewayContractIsolation)' ./api ./internal/server ./tools/archguard
	go -C "$(BACKEND_DIR)" test -count=1 -mod=readonly ./internal/service/protohttp

PYTHON ?= python3
OPENAPI_OUT ?= api/openapi.yaml
openapi check-openapi:
	cd "$(BACKEND_DIR)" && "$(PYTHON)" -I -B tools/openapi/render.py --out "$(OPENAPI_OUT)" $(if $(filter check-openapi,$@),--check)

wire:
	go -C "$(BACKEND_DIR)" tool wire gen ./cmd/...

check-wire:
	go -C "$(BACKEND_DIR)" tool wire diff ./cmd/...

fmt:
	$(PS) $(COMMON_ARGS) -Task fmt

fmt-check:
	$(PS) $(COMMON_ARGS) -Task fmt-check

vet:
	$(PS) $(COMMON_ARGS) -Task vet

lint:
	$(PS) $(COMMON_ARGS) -Task lint

lint-all:
	$(PS) $(COMMON_ARGS) -Task lint-all

docs-check:
	$(PS) $(COMMON_ARGS) -Task docs-check -VerifyDocTargets

check-contracts:
	$(PS) $(COMMON_ARGS) -Task check-contracts

check-schema:
	$(PS) -NoProfile -ExecutionPolicy Bypass -File scripts/task.test.ps1
	$(PS) $(COMMON_ARGS) -Task check-schema $(if $(DATABASE_URL),-DatabaseUrl "$(DATABASE_URL)")

archmap:
	go -C "$(BACKEND_DIR)" run -mod=readonly ./cmd/archmap

check-arch:
	$(PS) $(COMMON_ARGS) -Task check-arch $(if $(filter 1,$(STRICT_ARCH)),-StrictArch)

test-unit:
	$(PS) $(COMMON_ARGS) -Task test-unit

test-pkg:
	$(PS) $(COMMON_ARGS) -Task test-pkg -Pkg "$(PKG)" $(if $(RUN),-Run "$(RUN)") $(if $(DATABASE_URL),-DatabaseUrl "$(DATABASE_URL)") $(if $(TEST_DB_MODE),-TestDbMode "$(TEST_DB_MODE)")

test-all:
	$(PS) $(COMMON_ARGS) -Task test-all $(if $(DATABASE_URL),-DatabaseUrl "$(DATABASE_URL)") $(if $(TEST_DB_MODE),-TestDbMode "$(TEST_DB_MODE)") $(if $(filter 1,$(STRICT_ARCH)),-StrictArch)

bench-fast:
	$(PS) $(COMMON_ARGS) -Task bench-fast $(if $(DATABASE_URL),-DatabaseUrl "$(DATABASE_URL)")

docker-build:
	$(PS) $(COMMON_ARGS) -Task docker-build -ImageTag "$(IMAGE_TAG)"

.PHONY: check-gateways fetch-gateways
check-gateways fetch-gateways:
	@set -eu; cd "$(BACKEND_DIR)"; temp=$$(mktemp -d); trap 'rm -rf "$$temp"' EXIT; \
	sh deploy/docker/gateway-source.sh "$$temp"; \
	if [ "$@" = check-gateways ]; then $(MAKE) -C "$$temp/kratos" check; \
	else GOWORK=off go -C "$$temp/kratos" build -mod=readonly -trimpath -o "$$PWD/bin/" ./cmd/business-gateway ./cmd/openapi-gateway; fi
