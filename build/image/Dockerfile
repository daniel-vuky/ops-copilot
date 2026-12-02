# Ops Copilot release images (ADR 0001 §15): one Dockerfile, two targets.
#
# - ops-copilot: distroless, the `api` investigator.
# - ops-copilot-cli: Debian slim with Node and the pinned Claude CLI, the
#   `cli` investigator (ADR 0003 §4).
#
# Build through `make images`, which passes the build args below. The builder
# stages start from the pinned toolchain image (ADR 0001 §14), a local image
# that only the default `docker` buildx driver can see; a docker-container
# builder fails to resolve it. Needs BuildKit (cache mounts, --network=none).
#
# Both images run as 65532:65532, so a host can switch image without
# re-owning /data. Base images are pinned by OCI index digest; bump the
# digest and the tag comment together.
#
# MCPGODEBUG must be unset or valid wherever either image runs (ADR 0014
# decision 1): the MCP SDK reads it at package init, before the binary
# validates its configuration, and panics on a malformed value. Neither image
# sets it; the extract child gets only GOMEMLIMIT.

# Required: the toolchain image tag (make print-image). No default, so a build
# outside make fails instead of using some other toolchain.
ARG TOOLCHAIN_IMAGE
# The version baked into the binary and the revision label (make images
# passes the commit).
ARG VERSION=dev

# ---------------------------------------------------------------------------
# build: the SPA, then the static Go binary that embeds it.
FROM ${TOOLCHAIN_IMAGE} AS build
WORKDIR /src

# Directories the final stages copy with their owner and mode, created empty
# here because the distroless image has no shell to make them. Each sits one
# level below the directory a final stage copies, because COPY keeps the mode
# of the entries inside a source directory but not of the directory itself,
# and `COPY --chmod` reaches a destination directory COPY has to create only
# on newer BuildKit: 0.28 (Docker 29) applies it, 0.20 (Docker 28.0, the CI
# runner) creates that directory 0755 and ignores --chmod for it.
# Copying the parent into an existing destination (/ or /home) leaves that
# destination's owner and mode alone.
RUN install -d -m 0700 /out/data-root/data /out/home-root/ops-copilot /out/home-root/ops-copilot/.claude

# Dependencies before sources, so a source edit reuses the install layer.
COPY web/package.json web/pnpm-lock.yaml web/
RUN --mount=type=cache,target=/cache/pnpm-store \
    pnpm -C web install --frozen-lockfile

# The build ends with scripts/check-dist.mjs, as in make build-web.
# web/src/main.tsx imports the glass layer straight from design/ui.
COPY web/ web/
COPY design/ui/oc-glass.css design/ui/oc-glass.css
RUN pnpm -C web run build

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/cache/go-mod \
    go mod download

COPY cmd/ cmd/
COPY internal/ internal/

# Same flags as make build-go, plus -X main.version; keep the two in step.
# ARG VERSION sits here so a new commit reuses every layer above.
ARG VERSION
RUN --mount=type=cache,target=/cache/go-mod \
    --mount=type=cache,target=/cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ops-copilot ./cmd/ops-copilot

# ---------------------------------------------------------------------------
# cli-deps: the Claude CLI from the lockfile, plus what Node needs at runtime.
FROM ${TOOLCHAIN_IMAGE} AS cli-deps
WORKDIR /opt/claude-cli

# The lockfile pins every tarball by sha512. Scripts are off during the
# download; the package's own install script then runs with no network, so
# it can only link the platform binary npm already verified.
COPY build/image/claude-cli/package.json build/image/claude-cli/package-lock.json ./
RUN npm ci --omit=dev --ignore-scripts --no-audit --no-fund

# Timestamps differ on every cold install; zeroing them (symlinks included)
# keeps every file of the CLI layer the same across builds of the same
# lockfile. Only the /opt entry the final COPY touches still carries the
# build time. The touch must share this RUN with install.cjs: in a later RUN,
# overlayfs copies each name of the hard-linked ~370 MB binary up on its own,
# and the image would store it twice. The last lines fail the build, naming
# the files, if that ever happens.
RUN --network=none set -eu; \
    cd node_modules/@anthropic-ai/claude-code; \
    node install.cjs; \
    find /opt/claude-cli -exec touch -h -d @0 {} +; \
    big="$(find /opt/claude-cli -type f -size +100M -links 1)"; \
    if [ -n "$big" ]; then echo "CLI binary stored more than once: $big" >&2; exit 1; fi

# debian:trixie-slim lacks libatomic, which Node links on some architectures
# (arm64, not amd64). Stage it only where ldd lists it; cp -L copies the file,
# not the symlink. /out/lib always exists so the COPY in ops-copilot-cli works.
# Both binaries are dynamic: if one ever is not, ldd fails here and stops the
# build on purpose, so that a change of linking is looked at (no `|| true`).
RUN --network=none set -eu; \
    mkdir -p /out/lib; \
    for bin in /usr/local/node/bin/node /opt/claude-cli/node_modules/@anthropic-ai/claude-code/bin/claude.exe; do \
      lib="$(ldd "$bin" | awk '$1 == "libatomic.so.1" { print $3 }')"; \
      if [ -n "$lib" ]; then cp -L "$lib" /out/lib/libatomic.so.1; fi; \
    done

# ---------------------------------------------------------------------------
# ops-copilot: the static binary on distroless (CA bundle and tzdata
# included; the binary also embeds time/tzdata).
# Tag: static-debian13:nonroot
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS ops-copilot

# The store warns about a data dir open to group or others; /data is 0700
# (see the build stage for why the parent is copied).
COPY --from=build --chown=65532:65532 /out/data-root/ /

USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/ops-copilot"]

# Last, so that on a warm (cached) build a new commit changes only these
# layers. The binary stays root-owned, so the runtime user cannot replace it.
ARG VERSION
LABEL org.opencontainers.image.title="ops-copilot" \
      org.opencontainers.image.source="https://github.com/daniel-vuky/ops-copilot" \
      org.opencontainers.image.revision="${VERSION}"
COPY --from=build /out/ops-copilot /ops-copilot

# ---------------------------------------------------------------------------
# ops-copilot-cli: the same binary beside Node and the pinned Claude CLI.
# Nothing is installed with apt: every file comes from the toolchain stages.
# Tag: trixie-slim
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS ops-copilot-cli

# Stable layers first: on a warm (cached) build they change only with the
# toolchain or the CLI pin. On a cold build (every CI run) directory mtimes
# still give the Node and CLI layers new digests each time; issue #56 tracks
# making them reproducible.
# trixie-slim has no /etc/ssl. Both the Go binary (Google sign-in now; OSV,
# New Relic, SMTP and Google Chat later) and the CLI talk HTTPS, and Go's
# crypto/x509 reads this path.
COPY --from=cli-deps /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
# Only the node binary: no npm or npx, so nothing in the image installs code.
COPY --from=cli-deps /usr/local/node/bin/node /usr/local/bin/node
COPY --from=cli-deps /out/lib/ /usr/local/lib/
# One COPY keeps the hard link between the platform package's binary and
# bin/claude.exe; two would store the ~370 MB binary twice. Root-owned, so
# the runtime user cannot change the CLI.
COPY --from=cli-deps /opt/claude-cli /opt/claude-cli

# As root: register the staged libraries, expose the CLI on PATH, add the
# runtime user (no login, no lastlog entry) and drop every setuid/setgid bit
# so that user has no way back to root.
RUN set -eu; \
    ldconfig; \
    ln -s /opt/claude-cli/node_modules/@anthropic-ai/claude-code/bin/claude.exe /usr/local/bin/claude; \
    groupadd --gid 65532 ops-copilot; \
    useradd --uid 65532 --gid 65532 --home-dir /home/ops-copilot --no-create-home --no-log-init --shell /usr/sbin/nologin ops-copilot; \
    find / -xdev -perm /6000 -type f -exec chmod a-s {} +

USER 65532:65532

# Gate: node and the CLI start as the runtime user, offline, and the CLI is
# the version pinned in package.json. A throwaway HOME keeps whatever the CLI
# writes on start out of the image.
RUN --network=none set -eu; \
    home="$(mktemp -d)"; \
    export HOME="$home"; \
    node --version; \
    want="$(node -p "require('/opt/claude-cli/package.json').dependencies['@anthropic-ai/claude-code']")"; \
    got="$(claude --version)"; \
    rm -rf "$home"; \
    echo "claude --version: $got"; \
    [ -n "$want" ] || { echo "no claude-code version in /opt/claude-cli/package.json" >&2; exit 1; }; \
    case "$got" in *"$want"*) ;; *) echo "want claude $want" >&2; exit 1 ;; esac

# The store warns about a data dir open to group or others. The CLI keeps its
# credentials under $HOME/.claude, where a volume can be mounted. All three
# are 0700 (see the build stage for why the parents are copied).
COPY --from=build --chown=65532:65532 /out/data-root/ /
COPY --from=build --chown=65532:65532 /out/home-root/ /home/
ENV HOME=/home/ops-copilot

EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/ops-copilot"]

# Last, so that on a warm (cached) build a new commit changes only these
# layers.
ARG VERSION
LABEL org.opencontainers.image.title="ops-copilot-cli" \
      org.opencontainers.image.source="https://github.com/daniel-vuky/ops-copilot" \
      org.opencontainers.image.revision="${VERSION}"
COPY --from=build /out/ops-copilot /usr/local/bin/ops-copilot
