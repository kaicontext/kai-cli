# syntax=docker/dockerfile:1
#
# kai-ci — toolbox image for running the kai CLI inside CI workflow pods
# (kai capture / kai review analyze / curl ingest). The kai-server review
# workflow (.kailab/workflows/kai-review.yml) points its job container.image
# at registry.kaicontext.com/kai-ci:latest.
#
# BUILD CONTEXT must be the workspace root that holds the four module dirs side
# by side (kai-cli/, kai-core/, kai-engine/, kai-tui/), because `kai review
# analyze` depends on kai-engine packages (finding, shouldtouch,
# safetygate/reachback) that are not in the published kai-engine tag yet.
#
# TWO binaries ship here. `kai` runs the review and the graph capture; `kit`
# runs the CODING HARNESS, which is what a Cloud Agent job executes. They are
# separate binaries and both are required: `kai do` merely resolves a managed
# `kit` and execs it, which in a pod would mean a download on every job.
#
# WARNING — the replace directives below make this image contain WHATEVER IS
# CHECKED OUT, not what go.mod names. Build from known refs (a tag or a pinned
# sha per module), never from an operator's working state: kai-cli and kai-tui
# both pin kai-engine v0.6.37, and a checkout sitting on a feature branch would
# silently ship unreleased engine code under that version number. build.sh
# reports the ref of each module for exactly this reason.
#
# Build with build.sh, or:
#
#   cd <workspace-root>            # dir containing kai-cli/ kai-core/ kai-engine/
#   docker buildx build --platform linux/amd64 \
#     -f kai-cli/deploy/kai-ci/Dockerfile \
#     -t registry.kaicontext.com/kai-ci:latest .
#
# The builder runs NATIVELY (BUILDPLATFORM) and CROSS-compiles the CGO binary
# to the target arch — compiling under qemu emulation crashes the Go toolchain
# ("signal: illegal instruction"), so we never emulate the compile.

FROM --platform=$BUILDPLATFORM golang:1.25-bookworm AS builder
ARG TARGETARCH
# tree-sitter is a CGO binding, so we need a C compiler for the TARGET arch.
# (sqlite is modernc/pure-Go and needs none.) Install the cross-gcc when the
# target differs from the native build arch.
# NB: the cross gcc alone is not enough for CGO — the TARGET libc dev headers
# (libc6-dev-<arch>-cross) are required, and --no-install-recommends omits them.
RUN set -eux; \
    apt-get update; \
    case "$TARGETARCH" in \
      amd64) apt-get install -y --no-install-recommends gcc-x86-64-linux-gnu libc6-dev-amd64-cross ;; \
      arm64) apt-get install -y --no-install-recommends gcc-aarch64-linux-gnu libc6-dev-arm64-cross ;; \
    esac; \
    rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY kai-cli/    kai-cli/
COPY kai-core/   kai-core/
COPY kai-engine/ kai-engine/
COPY kai-tui/    kai-tui/
# kai's version is an ldflag, not a source constant: cmd/kai/main.go's default
# ("0.34.5") is stale by design and only release builds overwrite it. Without
# this the image's kai reports that default, and every review log prints
# "Update available: 0.34.5 → <the version actually running>". Pass the tag
# WITHOUT its leading v, as ci.yml's release builds do. Empty (a local build.sh
# run from a branch) keeps the source default. kit needs nothing: its version is
# a source constant bumped at release.
ARG KAI_VERSION=
# Build against local sources via replace directives (deterministic — overrides
# the pinned kai-engine v0.1.3 / kai-core v0.1.0 with the checked-out code, at
# any version). CC points at the target-arch cross compiler for CGO.
#
# kai-core is the exception for kai: it is built from the RELEASED module that
# go.mod names, fetched with the gh_token build secret, not from ../kai-core.
# kai-engine keys its reuse of parse results on kai-core's released version
# and checksum (snapshot/parse_reuse.go), and a directory replace has neither,
# so a kai built that way parses every file on every run. Without the secret
# the build falls back to ../kai-core and says so. The secret is mounted for
# this step only and is not in any layer.
RUN --mount=type=secret,id=gh_token set -eux; \
    case "$TARGETARCH" in \
      amd64) CC=x86_64-linux-gnu-gcc ;; \
      arm64) CC=aarch64-linux-gnu-gcc ;; \
      *) CC=gcc ;; \
    esac; \
    cd kai-cli; \
    go mod edit -replace github.com/kaicontext/kai-engine=../kai-engine; \
    if [ -s /run/secrets/gh_token ]; then \
      set +x; \
      git config --global url."https://x-access-token:$(cat /run/secrets/gh_token)@github.com/".insteadOf "https://github.com/"; \
      set -x; \
      export GOPRIVATE='github.com/kaicontext/*'; \
    else \
      echo "WARNING: no gh_token secret: kai-core is built from ../kai-core, so kai reuses no parse results"; \
      go mod edit -replace github.com/kaicontext/kai-core=../kai-core; \
    fi; \
    CC="$CC" CGO_ENABLED=1 GOOS=linux GOARCH="$TARGETARCH" \
      go build -trimpath -ldflags="-w -s${KAI_VERSION:+ -X main.Version=$KAI_VERSION}" -o /out/kai ./cmd/kai; \
    rm -f /root/.gitconfig; \
    go version -m /out/kai | grep 'kaicontext/kai-core' | tee /out/kai-core.dep; \
    if [ -s /run/secrets/gh_token ] && ! grep -Eq 'kai-core[[:space:]]+v[0-9][^[:space:]]*[[:space:]]+h1:' /out/kai-core.dep; then \
      echo "kai was not built against a released kai-core (version and checksum missing from its build info)"; exit 1; \
    fi

# kit — the coding harness a Cloud Agent job runs. Same replace treatment as
# kai-cli above, and it must be explicit: kai-tui carries these replaces in a
# go.work that is gitignored and untracked, so it does not exist in a clean
# build context.
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) CC=x86_64-linux-gnu-gcc ;; \
      arm64) CC=aarch64-linux-gnu-gcc ;; \
      *) CC=gcc ;; \
    esac; \
    cd kai-tui; \
    go mod edit -replace github.com/kaicontext/kai-engine=../kai-engine; \
    go mod edit -replace github.com/kaicontext/kai-core=../kai-core; \
    CC="$CC" CGO_ENABLED=1 GOOS=linux GOARCH="$TARGETARCH" \
      go build -trimpath -ldflags="-w -s" -o /out/kit ./cmd/kit

FROM debian:bookworm-slim
# Tools the review workflow invokes: git (checkout), jq (JSON assembly),
# curl (ingest POST), ca-certificates (HTTPS to kailab). bash ships in the base.
# Retry the install: this layer runs under emulation on an arm64 host, where
# dpkg/perl postinst can transiently fail; a native amd64 build never sees this.
RUN set -eux; export DEBIAN_FRONTEND=noninteractive; \
    for i in 1 2 3; do \
      apt-get update && apt-get install -y --no-install-recommends \
        git jq curl ca-certificates && break; \
      echo "apt attempt $i failed; retrying"; sleep 3; \
    done; \
    command -v git && command -v jq && command -v curl; \
    rm -rf /var/lib/apt/lists/*
COPY --from=builder /out/kai /usr/local/bin/kai
COPY --from=builder /out/kit /usr/local/bin/kit
# Fail the BUILD rather than a job: a missing kit surfaces otherwise as a red
# agent run, minutes into a paid engagement. Presence-and-executable rather than
# `--version`, because this final stage runs under qemu emulation on an arm64
# host and a flaky emulated exec would fail builds for the wrong reason.
RUN test -x /usr/local/bin/kai && test -x /usr/local/bin/kit
WORKDIR /workspace
CMD ["/bin/bash"]
