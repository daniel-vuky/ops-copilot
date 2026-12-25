# Ops Copilot developer entry point (ADR 0001 §14).
#
# Every Go, Node and lint command runs inside the pinned toolchain image, so
# the host needs only Docker, make and git. Recipes and the docker wrapper use
# make's default /bin/sh (POSIX only, no bash features). Works with GNU make
# 3.81 (macOS default). Run make from the main checkout, not a git worktree.

.DEFAULT_GOAL := help

# The toolchain image is tagged by the git hash of its Dockerfile, so any edit
# to the Dockerfile gives a new tag and the next target rebuilds the image.
# Only the Dockerfile is hashed: if it ever COPYs a file from build/toolchain,
# fold that file into the hash too, or edits to it will not trigger a rebuild.
TOOLCHAIN_DOCKERFILE := build/toolchain/Dockerfile
TOOLCHAIN_TAG := $(shell git hash-object $(TOOLCHAIN_DOCKERFILE) 2>/dev/null | cut -c1-12)
ifeq ($(TOOLCHAIN_TAG),)
$(error cannot hash build/toolchain/Dockerfile; is git installed?)
endif
TOOLCHAIN_IMAGE := ops-copilot-toolchain:$(TOOLCHAIN_TAG)

# Runs a command in the toolchain as the host user over the bind-mounted
# checkout, with the shared cache volume at /cache. CGO_ENABLED=0 is passed
# here too (ADR 0001 §3) so build, test and lint get it even if the image
# env changes.
# - --init: a real PID 1 forwards SIGINT/SIGTERM (node, pnpm and bash as
#   PID 1 ignore them, so Ctrl-C would not stop the container).
# - TTY: -it is added at recipe time, only when both stdin and stdout are
#   terminals (CI, pipes and redirects get no TTY). The test runs in the body
#   of a small sh wrapper, where fd 0 and fd 1 are the recipe's own (after
#   any redirection on the recipe line), not inside $$(...), where fd 1 would
#   be the capture pipe. The `$$` survives `:=` as a single `$`, so nothing
#   is decided at parse time.
RUN_ARGS := --rm --init --user $(shell id -u):$(shell id -g) --cap-drop ALL --security-opt no-new-privileges -e CGO_ENABLED=0 -v "$(CURDIR)":/src -w /src -v ops-copilot-cache:/cache $(TOOLCHAIN_IMAGE)
TTY_WRAP = sh -c 'if test -t 0 && test -t 1; then set -- -it "$$@"; fi; $(1) "$$@"' ops-copilot-run
RUN := $(call TTY_WRAP,exec docker run) $(RUN_ARGS)

# Release images (ADR 0001 §15), built from build/image/Dockerfile. Each
# variable can be set on the command line (CI passes VERSION=<sha>).
# - VERSION goes into main.version and the revision label: the commit, plus
#   -dirty when the tree has uncommitted or untracked changes, so a local
#   image never claims a commit it was not built from.
# - CLAUDE_VERSION is the CLI pin, read from build/image/claude-cli/package.json,
#   its only source.
# Both use ?= (expanded on use), so other targets do not run git or sed.
IMAGE_DOCKERFILE := build/image/Dockerfile
IMAGE_NAME ?= ops-copilot
CLI_IMAGE_NAME ?= ops-copilot-cli
IMAGE_TAG ?= local
VERSION ?= $(shell git rev-parse HEAD)$(if $(shell git status --porcelain),-dirty)
CLAUDE_VERSION ?= $(shell sed -n 's|.*"@anthropic-ai/claude-code": *"\([^"]*\)".*|\1|p' build/image/claude-cli/package.json)

# The test binaries smoke-images compiles and runs inside the images (ADR 0029
# decision 12), relative to the repository root.
STORE_CHECK := bin/imagecheck-store.test
CLI_CHECK := bin/imagecheck-cli.test

# Every shell script of the repository (ADR 0028 decision 11): tracked or new,
# not ignored. The loop drops a script that is deleted from the worktree but
# still in the index. `=` (expanded on use), so other targets do not run git.
SHELL_SCRIPTS = $(shell git ls-files --cached --others --exclude-standard '*.sh' | while IFS= read -r f; do if test -f "$$f"; then printf '%s\n' "$$f"; fi; done)

.PHONY: help toolchain .toolchain-ready shell check lint test build web-deps lint-web test-web build-web lint-sh lint-go test-go build-go verify-ui clean images smoke-images print-image print-run

help: ## Show this help
	@echo 'Usage: make <target>'
	@echo
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z][a-zA-Z0-9_-]*:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

toolchain: ## Build the pinned toolchain image
	docker build -t $(TOOLCHAIN_IMAGE) build/toolchain

# Internal: build the toolchain image only when this tag is missing. Every
# in-container target depends on it.
.toolchain-ready:
	@docker image inspect $(TOOLCHAIN_IMAGE) >/dev/null 2>&1 || $(MAKE) toolchain

shell: .toolchain-ready ## Open an interactive bash shell in the toolchain
	$(RUN) bash

# Aggregate targets. Order is a recipe of sequential recursive makes, not
# prerequisites, so make -j cannot reorder or interleave the steps: the
# frontend goes before Go because the binary embeds web/dist (ADR 0001 §13).
check: ## Run lint, test and build, stopping at the first failure
	$(MAKE) lint
	$(MAKE) test
	$(MAKE) build

lint: ## Lint the frontend, then the shell scripts, then the Go code
	$(MAKE) lint-web
	$(MAKE) lint-sh
	$(MAKE) lint-go

test: ## Run the frontend tests, then the Go tests
	$(MAKE) test-web
	$(MAKE) test-go

build: ## Build the frontend into web/dist/app, the Go binary, then check the embedded UI
	$(MAKE) build-web
	$(MAKE) build-go
	$(MAKE) verify-ui

web-deps: .toolchain-ready ## Install the frontend dependencies from the lockfile
	$(RUN) pnpm -C web install --frozen-lockfile

# Scripts are always called with `run`: in pnpm 12 a built-in command wins
# over a script of the same name.
lint-web: web-deps ## Lint and type-check the frontend (ESLint, tsc)
	$(RUN) pnpm -C web run lint

test-web: web-deps ## Run the frontend tests (Vitest)
	$(RUN) pnpm -C web run test

# The build ends with scripts/check-dist.mjs, which fails on output the CSP
# would block or the immutable asset cache would serve stale.
build-web: web-deps ## Build the frontend into web/dist/app with Vite
	$(RUN) pnpm -C web run build

# One call over all scripts, from the repository root, so -x can follow a
# `# shellcheck source=<path from the root>` directive into a sourced script.
# The first line refuses a file name git would quote (the list would drop it)
# or the host shell would interpret, before the list is expanded into a recipe
# line. An empty list fails: it means git could not list the files.
lint-sh: .toolchain-ready ## Lint the shell scripts with shellcheck
	@if git ls-files --cached --others --exclude-standard '*.sh' | LC_ALL=C grep '[^A-Za-z0-9._/-]' >&2; then echo 'lint-sh: the script name above may hold only A-Z a-z 0-9 . _ / and -' >&2; exit 1; fi
	@test -n "$(SHELL_SCRIPTS)" || { echo 'lint-sh: found no shell script (not a git checkout?)' >&2; exit 1; }
	$(RUN) shellcheck -x -- $(SHELL_SCRIPTS)

# Go's ./... skips web/node_modules only because pnpm's isolated linker puts
# the real packages under .pnpm (a dot-dir, which Go ignores) and the
# top-level entries are symlinks (which Go does not follow). Switching to
# nodeLinker: hoisted or shamefullyHoist would pull .go files from npm
# packages into ./... . Do not add a web/go.mod to fence it off either: it
# would break the go:embed of web/dist.
# The second line vets the darwin build of localfs (free_darwin.go), which
# the linux toolchain never compiles otherwise.
lint-go: .toolchain-ready ## Lint the Go code with golangci-lint
	$(RUN) golangci-lint run ./...
	$(RUN) env GOOS=darwin GOARCH=arm64 go vet ./internal/platform/backup/adapters/localfs/

test-go: .toolchain-ready ## Run the Go tests
	$(RUN) go test ./...

# CGO_ENABLED=0 comes from RUN and the image env (ADR 0001 §3). The image
# build in build/image/Dockerfile runs the same go build, plus -X
# main.version; keep the two in step.
build-go: .toolchain-ready ## Build the static binary into bin/ops-copilot
	$(RUN) go build -trimpath -ldflags "-s -w" -o bin/ops-copilot ./cmd/ops-copilot

# Compiles the embedded web/dist into a test binary and serves it through the
# router: index.html, every file it references, every font the CSS
# references and every other embedded file must answer 200 with the right
# (never application/octet-stream) Content-Type. Without
# OC_REQUIRE_UI=1 the test skips, so a plain go test passes before any
# frontend build. The recipe keeps go test's exit status, then also fails
# unless the -v output shows TestEmbeddedUI passed, so a renamed test, a
# changed -run pattern or a skip cannot pass silently (POSIX sh only).
verify-ui: .toolchain-ready ## Check that the Go build embeds the built UI
	@out=$$($(RUN) env OC_REQUIRE_UI=1 go test -v -count=1 -run '^TestEmbeddedUI$$' ./cmd/ops-copilot 2>&1); status=$$?; \
	printf '%s\n' "$$out"; \
	if [ $$status -ne 0 ]; then exit $$status; fi; \
	if ! printf '%s\n' "$$out" | grep -q '^--- PASS: TestEmbeddedUI '; then \
		echo 'verify-ui: TestEmbeddedUI did not run and pass' >&2; exit 1; \
	fi

# Builds both release images from one Dockerfile, with the toolchain image as
# the builder stage, so they use the same pinned Go and Node as make build.
# - The toolchain is a local image, so this needs the default `docker` buildx
#   driver (a docker-container builder cannot see local images).
# - --provenance=false keeps each result a plain image manifest, not an index
#   with an attestation, so the local tag is what gets re-tagged and pushed.
# - The Dockerfile's BuildKit cache mounts live in the builder's own cache,
#   not in the ops-copilot-cache volume the other targets use;
#   `docker builder prune` clears them.
images: .toolchain-ready ## Build the ops-copilot and ops-copilot-cli images (VERSION, IMAGE_TAG)
	@test -n "$(VERSION)" || { echo 'images: VERSION is empty (not a git checkout?)' >&2; exit 1; }
	docker build --provenance=false -f $(IMAGE_DOCKERFILE) --build-arg TOOLCHAIN_IMAGE=$(TOOLCHAIN_IMAGE) --build-arg VERSION=$(VERSION) --target ops-copilot -t $(IMAGE_NAME):$(IMAGE_TAG) .
	docker build --provenance=false -f $(IMAGE_DOCKERFILE) --build-arg TOOLCHAIN_IMAGE=$(TOOLCHAIN_IMAGE) --build-arg VERSION=$(VERSION) --target ops-copilot-cli -t $(CLI_IMAGE_NAME):$(IMAGE_TAG) .

# Starts each image built by `images` and checks it through Docker only (no
# host HTTP client): see build/image/smoke.sh. The default VERSION matches
# only images built from the same commit and dirty state, so run
# `make images smoke-images` together or pass the same VERSION to both.
# First it compiles the in-image checks (ADR 0029 decision 12): Go tests that
# smoke.sh mounts and runs inside the images, so the release binary carries
# nothing of them. bin/ is out of the build context.
smoke-images: .toolchain-ready ## Smoke-test the images built by `make images` (VERSION, IMAGE_TAG)
	@test -n "$(CLAUDE_VERSION)" || { echo 'smoke-images: CLAUDE_VERSION is empty (read from build/image/claude-cli/package.json)' >&2; exit 1; }
	$(RUN) go test -c -o $(STORE_CHECK) ./internal/knowledge/adapters/sqlite
	$(RUN) go test -c -o $(CLI_CHECK) ./internal/investigations/adapters/claudecli
	IMAGE='$(IMAGE_NAME):$(IMAGE_TAG)' KIND=app VERSION='$(VERSION)' TOOLCHAIN_IMAGE='$(TOOLCHAIN_IMAGE)' STORE_CHECK='$(CURDIR)/$(STORE_CHECK)' sh build/image/smoke.sh
	IMAGE='$(CLI_IMAGE_NAME):$(IMAGE_TAG)' KIND=cli VERSION='$(VERSION)' TOOLCHAIN_IMAGE='$(TOOLCHAIN_IMAGE)' STORE_CHECK='$(CURDIR)/$(STORE_CHECK)' CLI_CHECK='$(CURDIR)/$(CLI_CHECK)' CLAUDE_VERSION='$(CLAUDE_VERSION)' sh build/image/smoke.sh

# Keeps the tracked web/dist/.gitkeep, so go:embed still has a file to match.
# The test lets clean succeed when web/dist is absent.
clean: ## Remove build outputs (bin, web/dist/*)
	rm -rf bin
	[ ! -d web/dist ] || find web/dist -mindepth 1 -maxdepth 1 ! -name .gitkeep -exec rm -rf {} +

# Hidden helpers for scripts and checks.
print-image:
	@echo $(TOOLCHAIN_IMAGE)

# Prints the same docker command RUN executes, as a plain prefix for
# $$(make -s print-run) <cmd>: the TTY test is evaluated (captured that way,
# stdout is a pipe, so it never carries -it) and the quotes around the
# checkout path are stripped by the shell.
print-run:
	@$(call TTY_WRAP,echo docker run) $(RUN_ARGS)
