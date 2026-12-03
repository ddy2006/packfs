# packfs CLI image: build the Go binary in a builder stage and keep only the
# runtime binary plus the data-plane / metadata-plane shell wrappers.
#
# Build context is the repository root (see Makefile: ../..).

# ---------- stage 1: builder ----------
FROM golang:1.27.2 AS builder

ARG GOPROXY=https://goproxy.cn
ARG VERSION=dev

ENV GOPROXY=${GOPROXY} \
    CGO_ENABLED=1

WORKDIR /src

# go-sqlite3 is CGO, so the builder needs a C compiler.
RUN apt-get update && apt-get install -y --no-install-recommends \
        build-essential \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY internal ./internal
COPY cmd/cli ./cmd/cli

RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go build -trimpath -ldflags="-s -w" -o /out/packfs ./cmd/cli

# ---------- stage 2: runtime ----------
FROM debian:13-slim

ARG VERSION=dev

LABEL maintainer="wukaichao@gmail.com" \
      version="${VERSION}" \
      description="packfs CLI with data-plane and metadata-plane workflow scripts"

RUN apt-get update && apt-get install -y --no-install-recommends \
        bash \
        ca-certificates \
        jq \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*

COPY --from=builder /out/packfs /usr/local/bin/packfs
COPY build/cli/scripts /usr/local/lib/packfs/scripts

RUN chmod +x /usr/local/lib/packfs/scripts/*.sh

# Scripts are callable by name; `packfs` remains on the normal PATH too.
# Only PACKFS_WORK_ROOT is fixed here. The other paths are derived by
# common.sh so `-e PACKFS_WORK_ROOT=/host/work` moves everything together.
ENV PATH=/usr/local/lib/packfs/scripts:${PATH} \
    PACKFS_WORK_ROOT=/work \
    TZ=Asia/Shanghai

WORKDIR /work

# No ENTRYPOINT: both `docker run ... packfs ...` and
# `docker run ... data-dataset-pack.sh` should work.
CMD ["packfs", "--help"]
