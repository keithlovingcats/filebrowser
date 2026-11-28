# Use bash on all platforms
# Windows users: Requires Git Bash (comes with Git for Windows: https://git-scm.com/download/win)
# Add C:\Program Files\Git\bin to your PATH, or run make from Git Bash terminal
ifeq ($(OS),Windows_NT)
    SHELL := C:/Program Files/Git/bin/bash.exe
    .SHELLFLAGS := -ec
else
    SHELL := /bin/bash
endif

PLAYWRIGHT_TEST ?= "settings"
# Path to the dev-tools module, relative to backend/ (see backend/build/go.mod).
BACKEND_BUILD := build
# Resolves a dev-tool binary from backend/build (e.g. $(call backend_dev_tool,air)).
backend_dev_tool = $$(cd $(BACKEND_BUILD) && go tool -n $(1))

# git checkout remote branch PR
# git fetch origin pull/####/head:pr-####

.SILENT:

.PHONY: setup update build build-docker build-docker-gpu build-backend build-frontend embed-frontend run generate-docs
.PHONY: lint-frontend lint-backend lint test test-backend test-frontend check-all
.PHONY: check-translations sync-translations generate-translation-types test-playwright test-playwright-project test-playwright-performance playwright-base playwright-perf-base perf-check perf-smoke perf-baseline perf-dashboard run-proxy screenshots
.PHONY: check-icons generate-icons sync-icons

setup:
	echo "creating ./backend/test_config.yaml for local testing..."
	if [ ! -f backend/test_config.yaml ]; then \
		cp backend/config.yaml backend/test_config.yaml; \
	fi
	echo "installing backend dev tooling..."
	cd backend/build && go get tool
	cd backend/internal/web && mkdir -p dist
	echo "installing npm requirements for frontend..."
	cd frontend && npm i

# todo: updating build causes issues.
# 	cd backend/build && go get -u tool && go mod tidy
update:
	cd backend && go get -u ./... && go mod tidy
	cd frontend && npm update

build: build-frontend build-backend

build-docker:
	docker build --build-arg="VERSION=testing" --build-arg="REVISION=n/a" -t gtstef/filebrowser -f _docker/Dockerfile .

build-docker-slim:
	docker build --build-arg="VERSION=testing" --build-arg="REVISION=n/a" -t gtstef/filebrowser -f _docker/Dockerfile.slim .

build-docker-gpu:
	DOCKER_BUILDKIT=1 docker build --build-arg="VERSION=testing" --build-arg="REVISION=n/a" -t gtstef/filebrowser-gpu -f _docker/Dockerfile.gpu .

embed-frontend:
	@test -d frontend/dist || (echo "Missing frontend/dist; run 'make build-frontend' first." >&2 && exit 1)
	mkdir -p backend/internal/web/dist
	find backend/internal/web/dist -mindepth 1 ! -name '.gitkeep' ! -name 'config.generated.yaml' -delete
	cp -r frontend/dist/. backend/internal/web/dist/

build-backend: embed-frontend
	@echo "Building backend..."
	cd backend && go build -o filebrowser --ldflags="-w -s -X 'github.com/gtsteffaniak/filebrowser/backend/internal/version.CommitSHA=testingCommit' -X 'github.com/gtsteffaniak/filebrowser/backend/internal/version.Version=testing'"
	@echo "✓ Backend built successfully"

generate-docs:
	@echo "NOTE: Run 'make setup' if you haven't already."
	@echo "Generating swagger docs..."
	cd backend && $(call backend_dev_tool,swag) init --output swagger/docs
	@if [ "$$(uname)" = "Darwin" ]; then \
		sed -i '' '/func init/,+3d' backend/swagger/docs/docs.go; \
	else \
		sed -i '/func init/,+3d' backend/swagger/docs/docs.go; \
	fi
	@echo "Generating frontend config..."
	cd backend && FILEBROWSER_GENERATE_CONFIG=true go run .

build-frontend:
	@echo "Building frontend..."
	cd frontend && npm run build
	@echo "✓ Frontend built successfully"

lint-frontend:
	cd frontend && npm run lint && npm run i18n:check
	cd frontend && npm run typecheck

lint-backend:
	cd backend && GOLANGCI_LINT="$$(cd $(BACKEND_BUILD) && go tool -n golangci-lint)" && "$$GOLANGCI_LINT" run --path-prefix=backend

lint: lint-backend lint-frontend

test: test-backend test-frontend

check-all: lint test check-translations check-icons

check-icons:
	cd frontend && npm run icons:check

sync-icons:
	cd frontend && npm run icons:sync

generate-icons:
	cd frontend && npm run icons:sync

check-translations:
	cd frontend && npm run i18n:check

sync-translations:
	cd frontend && npm run i18n:sync

generate-translation-types:
	cd frontend && npm run i18n:types

reorder-translations:
	cd frontend && npm run i18n:reorder

cleanup-translations:
	cd frontend && npm run i18n:cleanup

# FFmpeg/ffprobe are optional locally (integration tests skip). CI installs ffmpeg.
test-backend:
	cd backend && go test -race -timeout=45s ./...

test-frontend:
	cd frontend && npm run test

# Playwright docker project names (match _docker/Dockerfile.playwright-<name>).
PLAYWRIGHT_PROJECTS := sharing settings noauth general jwt proxy previews oidc no-config screenshots

# Full matrix (default). To build/run a single project:
#   make test-playwright-project PROJECT=previews
# or:
#   make test-playwright PROJECT=previews
test-playwright: build-frontend embed-frontend
	cd backend && GOOS=linux go build -o filebrowser .
ifeq ($(PROJECT),)
	$(foreach p,$(PLAYWRIGHT_PROJECTS),docker build -t filebrowser-playwright-tests -f _docker/Dockerfile.playwright-$(p) . ;)
else
	docker build -t filebrowser-playwright-tests -f _docker/Dockerfile.playwright-$(PROJECT) .
endif

# Single-project convenience target (same as test-playwright PROJECT=...).
test-playwright-project:
	@test -n "$(PROJECT)" || (echo "PROJECT is required, e.g. make test-playwright-project PROJECT=previews"; exit 1)
	$(MAKE) test-playwright PROJECT=$(PROJECT)

# --- Listing performance (optional; does not affect test-playwright / CI playwright matrix) ---

# Same image as CI (chromium only). Matches _docker/Dockerfile.playwright-base on main.
playwright-base:
	DOCKER_BUILDKIT=1 docker build -t filebrowser-playwright-base \
		-f _docker/Dockerfile.playwright-base .

# Optional multi-browser base for local perf-check only (not used by test-playwright / GHCR publish).
PERF_PLAYWRIGHT_BROWSERS ?= chromium,firefox,webkit

playwright-perf-base:
	DOCKER_BUILDKIT=1 docker build -t filebrowser-playwright-perf-base \
		--build-arg PLAYWRIGHT_BROWSERS="$(PERF_PLAYWRIGHT_BROWSERS)" \
		-f _docker/Dockerfile.playwright-perf-base .

test-playwright-performance: build-frontend embed-frontend
	cd backend && GOOS=linux go build -o filebrowser .
	DOCKER_BUILDKIT=1 docker build --target ci -t filebrowser-playwright-performance \
		-f _docker/Dockerfile.playwright-performance .

PERF_GREP ?=
PERF_SKIP_BUILD ?=
PERF_SKIP_PLAYWRIGHT_BASE ?=
# Local runs repeat each scenario 3x and take the median; CI uses a single pass.
PERF_REPEATS ?= 3
PERF_BROWSERS ?= chromium,firefox,webkit

# Full local sweep: all three browsers, for cross-browser comparison.
# Only chromium feeds the CI baseline; the others are advisory insight.
perf-check:
ifndef PERF_SKIP_BUILD
	$(MAKE) build-frontend embed-frontend
else
	$(MAKE) embed-frontend
endif
	cd backend && GOOS=linux go build -o filebrowser .
ifndef PERF_SKIP_PLAYWRIGHT_BASE
	$(MAKE) playwright-perf-base PLAYWRIGHT_BROWSERS="$(PERF_PLAYWRIGHT_BROWSERS)"
endif
	@echo "Running listing performance tests (docker, browsers=$(PERF_BROWSERS), repeats=$(PERF_REPEATS))..."
	mkdir -p frontend/test-results/listing-performance-perf frontend/test-results/playwright-performance
	cd _docker && DOCKER_BUILDKIT=1 PERF_GREP="$(PERF_GREP)" PERF_BROWSERS="$(PERF_BROWSERS)" PERF_REPEATS="$(PERF_REPEATS)" docker compose run --rm --build local-playwright-performance
	@echo "--- Dashboard: make perf-dashboard  →  http://127.0.0.1:9323/dashboard/report.html ---"

# Fast local smoke test: small scales, chromium only, one pass. Seconds, not minutes.
perf-smoke:
	cd frontend && PERF_SCALES=100,1000 PERF_BROWSERS=chromium PERF_REPEATS=1 \
		npx playwright test -c playwright.performance.config.ts

# Regenerate the committed chromium baseline. Run this in the SAME environment
# as CI so timings are comparable: the baseline records worker count, browser
# version and Playwright version, and comparisons warn when they differ.
perf-baseline:
	@echo "Regenerating chromium baseline (PERF_UPDATE_BASELINE=1)..."
	cd frontend && PERF_UPDATE_BASELINE=1 PERF_BROWSERS=chromium \
		npx playwright test -c playwright.performance.config.ts
	@echo "Baseline written to frontend/tests/playwright/performance/perf-baseline.json"

perf-dashboard:
	cd frontend && node ./scripts/serve-perf-dashboard.mjs

# get version from environment variable, for example
# cd frontend && npm i @playwright/test && npx playwright install --with-deps chromium
# make PLAYWRIGHT_TEST=settings test-playwright-ui
test-playwright-ui: build-frontend embed-frontend
	docker stop local-playwright-tests || true
	docker rm local-playwright-tests || true
	rm -rf _docker/src/tmp/ || true && mkdir -p _docker/src/tmp/
	cp -r _docker/src/$(PLAYWRIGHT_TEST)/backend/* _docker/src/tmp/
	cp -r backend/reduce-rounded-corners.css _docker/src/tmp/no-rounded.css
	cp -r _docker/src/$(PLAYWRIGHT_TEST)/frontend/playwright.config.ts $(shell pwd)/frontend/playwright.config.ts
	cd backend && GOOS=linux go build -o ../_docker/src/tmp/filebrowser .
	docker build -t filebrowser-playwright-tests -f _docker/Dockerfile.playwright-local .
	docker run -d -p 80:80 --name local-playwright-tests -t filebrowser-playwright-tests .
	cd frontend && npx playwright test --ui

run-proxy: build-frontend
	cd _docker && docker compose up -d --build nginx-proxy-auth filebrowser

run-jwt: build-frontend
	cd _docker && docker compose up -d --build nginx-proxy-jwt filebrowser-jwt

# optional: install playwright locally
# once local playwright server is running, you can also watch the tests interactively with:
# cd frontend && npx playwright test --project dark-screenshots --ui
screenshots: build-frontend embed-frontend
	cd backend && GOOS=linux go build -o filebrowser --ldflags="-w -s -X 'github.com/gtsteffaniak/filebrowser/backend/internal/version.Version=latest'" .
	@echo "Running screenshots..."
	cd _docker && docker compose down && docker compose up --build local-playwright-screenshots
	@if [ -d ../filebrowserDocs ]; then \
		rm -rf ../filebrowserDocs/static/images/generated/; \
		cp -r ./frontend/generated ../filebrowserDocs/static/images/; \
		echo "Copied screenshots to ../filebrowserDocs/static/images/generated/"; \
	fi


# ---- relay fork: run it here, or build the deploy kit ---------------------------
# Everything runs with bash. Help: `make help`.
#
#   make run        build the host binary and run it in the foreground (no Docker):
#                   http://127.0.0.1:8088, config and data in ~/filebrowser-local
#                   (RUN_CONFIG=<yaml>, RUN_PORT=8088, RUN_SKIP_BUILD=1 skips the build)
#   make deploy     everything for the other machines, in deploy/out/ (gitignored — too big for git):
#                   the linux/amd64 image tar for deploy/vps, the windows/amd64 exe for deploy/windows,
#                   SHA256SUMS for both. Copy them next to the scripts (scp) — see deploy/README.md.
#                   (Docker is only used to build and export that image; nothing runs locally in a container)
.PHONY: help run deploy

IMAGE ?= filebrowser-relay:linux-amd64
RUN_CONFIG ?= $(HOME)/filebrowser-local/config.yaml
RUN_PORT ?= 8088
RELAY_VERSION ?= relay-$(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
RELAY_OUT := backend/dist/relay

help:
	@sed -n '/^# ---- relay fork/,/^\.PHONY: help /p' $(firstword $(MAKEFILE_LIST)) | sed 's/^# \{0,1\}//; /^\.PHONY:/d'
	@echo; echo 'Upstream targets (see the Makefile for details):'; grep '^\.PHONY' $(firstword $(MAKEFILE_LIST)) | sed 's/^\.PHONY: //' | tr '\n' ' ' | fold -s -w 100; echo

# Native run. The previous instance started with the same config is stopped first
# (it holds the port and the database); a busy port is replaced by a free one.
run: $(if $(RUN_SKIP_BUILD),,build)
	set -e; cfg="$(RUN_CONFIG)"; dir=$$(dirname "$$cfg"); mkdir -p "$$dir/cache"; \
    if [ ! -f "$$cfg" ]; then \
      printf '%s\n' '# Generated by `make run`. Edit freely (add sources under server.sources).' \
        'http:' '  port: $(RUN_PORT)' '  listen: "127.0.0.1"' 'server:' '  database:' \
        "    path: \"$$dir/database.sqlite\"" "  cacheDir: \"$$dir/cache\"" \
        '  sources:' '    - path: "$(HOME)/Downloads"' '      name: "downloads"' \
        'auth:' '  methods:' '    password:' '      enabled: true' '      minLength: 5' '      signup: false' \
        '    passkey:' '      enabled: false' > "$$cfg"; \
      echo "==> generated $$cfg (source: $(HOME)/Downloads; edit freely)"; \
    fi; \
    old=$$(pgrep -f "filebrowser -c $$cfg" || true); \
    if [ -n "$$old" ]; then echo "==> stopping the previous instance ($$old)"; kill $$old 2>/dev/null || true; \
      for i in $$(seq 1 40); do pgrep -f "filebrowser -c $$cfg" >/dev/null 2>&1 || break; sleep 0.25; done; \
      pkill -9 -f "filebrowser -c $$cfg" 2>/dev/null || true; fi; \
    port=$$(awk '/^http:/{f=1} f && /port:/{gsub(/[^0-9]/,"",$$2); print $$2; exit}' "$$cfg"); \
    if (exec 3<>/dev/tcp/127.0.0.1/$$port) 2>/dev/null; then exec 3>&- 2>/dev/null; \
      port=$$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'); \
      if [ "$$(uname -s)" = Darwin ]; then sed -i '' "s/^\(  port: \).*/\1$$port/" "$$cfg"; else sed -i "s/^\(  port: \).*/\1$$port/" "$$cfg"; fi; \
      echo "==> port was busy: $$cfg now uses port $$port"; fi; \
    echo "==> running http://127.0.0.1:$$port  (Ctrl+C to stop)"; exec ./backend/filebrowser -c "$$cfg"

# Everything the other machines need, in deploy/out/ (gitignored: the image tar is ~100 MB, far too
# big for git). The binaries are cross-compiled on the host (frontend once) and the image only
# copies the linux one in, so nothing compiles under emulation even on an arm64 Mac.
deploy:
	test -d frontend/node_modules || (cd frontend && npm ci)
	REBUILD_FRONTEND=1 RELAY_TARGETS="linux/amd64 windows/amd64" RELAY_VERSION=$(RELAY_VERSION) scripts/build-relay.sh
	DOCKER_BUILDKIT=1 docker build --platform linux/amd64 --build-arg BINARY=filebrowser-linux -t $(IMAGE) -f _docker/Dockerfile.relay .
	docker image inspect $(IMAGE) --format '    {{.Architecture}} image, {{.Size}} bytes'
	rm -rf deploy/out && mkdir -p deploy/out
	docker save -o deploy/out/filebrowser-relay-linux-amd64.tar $(IMAGE)
	cp $(RELAY_OUT)/filebrowser-windows.exe deploy/out/
	cd deploy/out && ( (sha256sum filebrowser-relay-linux-amd64.tar filebrowser-windows.exe 2>/dev/null || shasum -a 256 filebrowser-relay-linux-amd64.tar filebrowser-windows.exe) > SHA256SUMS )
	echo "==> deploy/out: $$(ls deploy/out | tr '\n' ' ')"; \
    echo "    VPS:      scp deploy/out/filebrowser-relay-linux-amd64.tar deploy/vps/*  vps:/root/app/filebrowser/   then:  bash deploy.sh"; \
    echo "    Windows:  deploy/out/filebrowser-windows.exe + deploy/windows/*   then:  run.cmd"
