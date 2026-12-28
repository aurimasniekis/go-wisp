SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
GO ?= go
PNPM ?= pnpm
CARGO ?= cargo
PYTHON ?= python3
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN := bin/wisp

# Pinned tools, installed into .bin/ by `make tools` (and on demand by the targets that need them). These are the only
# version pins for them: CI runs the same targets.
TOOLS_BIN := $(CURDIR)/.bin
GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION := v1.10.0
ACTIONLINT_VERSION := v1.7.12
GORELEASER_VERSION := v2.20.5
# Each tool is installed into a directory named after its version, so changing a pin installs the new version.
GOLANGCI := $(TOOLS_BIN)/golangci-lint-$(GOLANGCI_LINT_VERSION)/golangci-lint
GOVULNCHECK := $(TOOLS_BIN)/govulncheck-$(GOVULNCHECK_VERSION)/govulncheck
ACTIONLINT := $(TOOLS_BIN)/actionlint-$(ACTIONLINT_VERSION)/actionlint

# The companion and the UI are checked only once they are projects; until then their targets say so and succeed.
HAS_COMPANION := $(wildcard companion/Cargo.toml)
HAS_UI := $(wildcard ui/pnpm-lock.yaml)

.PHONY: all tools build test test-go race full-size vet lint golint lint-actions fmt fmt-check gen gen-check generate \
	generate-check vuln leak-check companion-check ui-deps ui go-licenses third-party-licenses ui-check test-companion test-ui check release-snapshot image brain-image \
	image-sources clean serve serve-dev account

all: build

# ---- Tools ----
tools: $(GOLANGCI) $(GOVULNCHECK) $(ACTIONLINT)

$(GOLANGCI):
	GOBIN=$(dir $@) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GOVULNCHECK):
	GOBIN=$(dir $@) $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

$(ACTIONLINT):
	GOBIN=$(dir $@) $(GO) install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

# ---- Build and test ----
build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/wisp

test: test-go test-companion test-ui

test-go:
	$(GO) test ./...

race:
	$(GO) test -race -count=1 ./...

# The tests that run smaller under the race detector, at their full size.
full-size:
	$(GO) test -count=1 -run '^(TestTopicsAtRandom|TestAppSnapshotSize)$$' ./internal/applog ./internal/api

vet:
	$(GO) vet ./...

# ---- Format and lint ----
fmt: $(GOLANGCI)
	$(GOLANGCI) fmt ./...
ifneq ($(HAS_COMPANION),)
	cd companion && $(CARGO) fmt --all
endif

fmt-check: $(GOLANGCI)
	$(GOLANGCI) fmt --diff ./...

lint: golint lint-actions

golint: $(GOLANGCI)
	$(GOLANGCI) run ./...

lint-actions: $(ACTIONLINT)
	$(ACTIONLINT)

vuln: $(GOVULNCHECK)
	$(GOVULNCHECK) ./...

leak-check:
	$(PYTHON) -I scripts/leak-check.py

# ---- Generated files ----
# Regenerate committed artefacts derived from code. Nothing is generated yet; generators (go generate directives,
# schema-derived types) are added to `gen` as they land.
gen:
	$(GO) generate ./...

# Fails when regenerating changes a tracked file.
gen-check: gen
	@git diff --exit-code || { echo "gen-check: generated files are out of date; run make gen and commit the result"; exit 1; }

# The names the bootstrap task uses; `gen` and `gen-check` are the house names (go-orbit, go-playhead, go-x).
generate: gen
generate-check: gen-check

# ---- Running the console locally ----
# make serve builds the UI and wisp, seeds DB from SETUP when DB has no setup yet, and runs the console in
# development mode on ADDR (loopback only; the key-encryption key is a dev key next to DB). Sign in with an account:
# make the first one with make account USERNAME=you. SERVE_FLAGS adds flags, such as SERVE_FLAGS=--terralink.
DB ?= data/wisp.db
SETUP ?= $(if $(wildcard wisp.setup.yaml),wisp.setup.yaml,wisp.setup.example.yaml)
ADDR ?= 127.0.0.1:8740
SERVE_FLAGS ?=

serve: ui build
	@mkdir -p $(dir $(DB))
	$(BIN) seed --db $(DB) --setup $(SETUP)
	$(BIN) serve --dev --db $(DB) --addr $(ADDR) --ui-dir ui/dist $(SERVE_FLAGS)

# make serve-dev is make serve with the UI from Vite's dev server (hot reload) on http://localhost:5173, which proxies
# /api to wisp on ADDR (the console's public URL is then Vite's). wisp stops when the dev server does.
serve-dev: ui-deps build
	@mkdir -p $(dir $(DB))
	$(BIN) seed --db $(DB) --setup $(SETUP)
	@$(BIN) serve --dev --db $(DB) --addr $(ADDR) --public-url http://localhost:5173 $(SERVE_FLAGS) & pid=$$!; \
	trap 'kill $$pid 2>/dev/null' EXIT INT TERM; \
	cd ui && WISP_DEV_API_URL=http://$(ADDR) $(PNPM) run dev

# make account USERNAME=you adds a console account to DB, asking for its password (serve's dev key must exist: run
# make serve or serve-dev once first).
account: build
	$(BIN) account add $(USERNAME) --db $(DB)

# ---- Companion (Rust) and UI (TypeScript) ----
companion-check:
ifeq ($(HAS_COMPANION),)
	@echo "companion-check: skipped (no companion/Cargo.toml yet)"
else
	cd companion && $(CARGO) fmt --all --check
	cd companion && $(CARGO) clippy --workspace --all-targets --locked -- -D warnings
	cd companion && $(CARGO) test --workspace --locked
endif

test-companion:
ifeq ($(HAS_COMPANION),)
	@echo "test-companion: skipped (no companion/Cargo.toml yet)"
else
	cd companion && $(CARGO) test --workspace --locked
endif

# The UI's dependencies, exactly as locked.
ui-deps:
	cd ui && $(PNPM) install --frozen-lockfile

# The UI's production build into ui/dist, which `go build -tags embedui` embeds (ui/embed_ui.go).
ui: ui-deps
	cd ui && $(PNPM) run build

# The licence texts of what the binary links and the UI embeds, which the release archives ship (.goreleaser.yml).
# go-licenses is the Go half, which needs no Node; it fails on a module without a licence file.
UI_LICENSES := third_party_licenses/npm.txt
go-licenses:
	GO="$(GO)" sh scripts/go-licences.sh third_party_licenses

third-party-licenses: go-licenses ui-deps
	cd ui && node scripts/third-party-licences.mjs ../$(UI_LICENSES)

ui-check:
ifeq ($(HAS_UI),)
	@echo "ui-check: skipped (no ui/pnpm-lock.yaml yet)"
else
	cd ui && $(PNPM) install --frozen-lockfile
	cd ui && $(PNPM) run gen:api
	@git diff --exit-code -- ui/src/api/schema.gen.ts || { echo "ui-check: ui/src/api/schema.gen.ts is out of date with api/openapi.json; run pnpm gen:api in ui and commit it"; exit 1; }
	cd ui && $(PNPM) run typecheck && $(PNPM) run lint && $(PNPM) run test && $(PNPM) run build
	cd ui && node scripts/third-party-licences.mjs ../$(UI_LICENSES)
endif

test-ui:
ifeq ($(HAS_UI),)
	@echo "test-ui: skipped (no ui/pnpm-lock.yaml yet)"
else
	cd ui && $(PNPM) run test
endif

# ---- The gate ----
# Everything CI runs, in one command. Ordered to fail fast: the static checks first, then the tests and the build.
check: fmt-check vet lint gen-check leak-check go-licenses race full-size vuln companion-check ui-check build

# ---- Release ----
# wisp's container image (Dockerfile, docs/container.md). IMAGE_TARGET=wisp-base leaves Claude Code out.
IMAGE ?= wisp:latest
IMAGE_TARGET ?= wisp
# Extra flags for every docker build of the image targets (the release adds provenance).
BUILD_FLAGS ?=
image:
	docker build $(BUILD_FLAGS) --platform linux/amd64 --target $(IMAGE_TARGET) --build-arg VERSION=$(VERSION) -t $(IMAGE) .

# The brain's container image (docker/brain.Dockerfile); the setup's brain.image names it.
# BRAIN_IMAGE_TARGET=brain-base leaves Claude Code out.
BRAIN_IMAGE ?= wisp-brain:latest
BRAIN_IMAGE_TARGET ?= brain
brain-image:
	docker build $(BUILD_FLAGS) -f docker/brain.Dockerfile --target $(BRAIN_IMAGE_TARGET) --build-arg VERSION=$(VERSION) \
		-t $(BRAIN_IMAGE) docker

# The source images of both images, to publish with them (docs/container.md): `make image` and `make brain-image` first,
# on the same builder. It fails unless each lists exactly the packages of its image (IMAGE, BRAIN_IMAGE).
SOURCE_IMAGE ?= $(IMAGE)-source
BRAIN_SOURCE_IMAGE ?= $(BRAIN_IMAGE)-source
image-sources:
	docker build $(BUILD_FLAGS) --platform linux/amd64 --target wisp-sources --build-arg VERSION=$(VERSION) -t $(SOURCE_IMAGE) .
	docker build $(BUILD_FLAGS) --platform linux/amd64 -f docker/brain.Dockerfile --target brain-sources --build-arg VERSION=$(VERSION) \
		-t $(BRAIN_SOURCE_IMAGE) docker
	scripts/check-image-sources.sh $(IMAGE) $(SOURCE_IMAGE) $(BRAIN_IMAGE) $(BRAIN_SOURCE_IMAGE)

# Local snapshot of the release archives in dist/ (never published). CI releases only from pushed v* tags.
# The binaries embed the web UI, which GoReleaser builds first (make ui), so this needs Node and pnpm.
release-snapshot:
	$(GO) run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean

clean:
	rm -rf bin dist
