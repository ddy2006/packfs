#!/usr/bin/env bash
# Docker-based astro test. The container runs the existing scripts unchanged:
#   bash full-pipeline.sh
# and adds --with-ec when PACKFS_TEST_PG_URL is set.
#
# Environment:
#   PACKFS_TEST_IMAGE               default packfs/astro:latest
#   PACKFS_TEST_WORK                default temporary directory; an explicit
#                                   path is always kept
#   PACKFS_TEST_PG_URL              optional; enables arcset/EC/recover
#   PACKFS_TEST_EC                  default 4+2 (used only with PG)
#   PACKFS_TEST_SHARD_MAX_BYTES     optional; passed as SHARD_MAX_BYTES
#   PACKFS_TEST_PARTITION_CAPACITY  optional; passed as PARTITION_CAPACITY
#   PACKFS_TEST_KEEP_WORK           1 keeps the default temporary directory
#   PACKFS_TEST_SKIP_BUILD          1 does not run `make build`

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
IMAGE="${PACKFS_TEST_IMAGE:-packfs/astro:latest}"
if [ -n "${PACKFS_TEST_WORK:-}" ]; then
    mkdir -p "$PACKFS_TEST_WORK"
    WORK="$(cd "$PACKFS_TEST_WORK" && pwd)"
    WORK_CREATED=0
else
    WORK="$(mktemp -d /tmp/packfs-astro-docker.XXXXXX)"
    WORK_CREATED=1
fi
PG_URL="${PACKFS_TEST_PG_URL:-}"
EC="${PACKFS_TEST_EC:-4+2}"
KEEP_WORK="${PACKFS_TEST_KEEP_WORK:-0}"

if [ "${PACKFS_TEST_SKIP_BUILD:-0}" != "1" ]; then
    make -C "$SCRIPT_DIR" build
fi

mkdir -p "$WORK"
args=(bash full-pipeline.sh)
if [ -n "$PG_URL" ]; then
    args+=(--with-ec --ec="$EC")
fi

docker_args=(
    --rm
    --add-host=host.docker.internal:host-gateway
    # Mount the parent of DATA_ROOT: full-pipeline.sh removes DATA_ROOT.
    -v "$WORK:/work"
    -e DATA_ROOT=/work/data
)
if [ -n "$PG_URL" ]; then
    docker_args+=(-e PACKFS_PG_URL="$PG_URL")
fi
if [ -n "${PACKFS_TEST_SHARD_MAX_BYTES:-}" ]; then
    docker_args+=(-e SHARD_MAX_BYTES="$PACKFS_TEST_SHARD_MAX_BYTES")
fi
if [ -n "${PACKFS_TEST_PARTITION_CAPACITY:-}" ]; then
    docker_args+=(-e PARTITION_CAPACITY="$PACKFS_TEST_PARTITION_CAPACITY")
fi

docker run "${docker_args[@]}" "$IMAGE" "${args[@]}"

if [ "$KEEP_WORK" = "1" ] || [ "$WORK_CREATED" = "0" ]; then
    echo "work kept: $WORK"
else
    rm -rf "$WORK"
fi
