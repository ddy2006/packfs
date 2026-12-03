FROM golang:1.27.2 AS build

ARG GOPROXY=https://goproxy.cn
ARG VERSION=dev

ENV GOPROXY=${GOPROXY}

WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY internal ./internal
COPY cmd/webui ./cmd/webui
COPY cmd/cli ./cmd/cli

RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" \
    -o /out/packfs-webui ./cmd/webui \
 && CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" \
    -o /out/packfs ./cmd/cli

FROM debian:13-slim

ARG VERSION=dev

LABEL maintainer="wukaichao@gmail.com" \
      version="${VERSION}"

WORKDIR /app
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/packfs-webui /usr/local/bin/packfs-webui
COPY --from=build /out/packfs /usr/local/bin/packfs
RUN mkdir -p /data/packfs/datasets /data/packfs/jobs

ENV PACKFS_WEBUI_ADDR=:8080 \
    PACKFS_DATASET_DB_DIR=/data/packfs/datasets \
    PACKFS_WEBUI_JOB_DIR=/data/packfs/jobs \
    PACKFS_BIN=/usr/local/bin/packfs \
    TZ=Asia/Shanghai

EXPOSE 8080
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/packfs-webui"]
