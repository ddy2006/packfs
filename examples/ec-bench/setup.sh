#!/usr/bin/env bash
# Prepare the host for the 8+4 shard EC benchmark.
#
# - selects the packfs CLI image and PostgreSQL image
# - starts an isolated PostgreSQL on 127.0.0.1:55432
# - stages clean source trees with hard links, excluding manifest.tsv and
#   generation.log
#
# This file is also sourced by run-case.sh for the shared helpers. main() runs
# only when this file is executed directly.
#
# Typical use on dcu:
#   bash examples/ec-bench/setup.sh
#   bash examples/ec-bench/setup.sh 25 100
#
# Override paths with PACKFS_EC_ROOT, PACKFS_EC_DATA_ROOT,
# PACKFS_EC_SOURCE_ROOT, PACKFS_EC_CASES_ROOT, PACKFS_EC_PG_PORT, etc.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../.." && pwd)

ROOT="${PACKFS_EC_ROOT:-/home/kaichao/packfs-ec-test}"
ROOT="${ROOT%/}"
DATA_ROOT="${PACKFS_EC_DATA_ROOT:-$ROOT/arcsets}"
SOURCE_ROOT="${PACKFS_EC_SOURCE_ROOT:-$ROOT/source}"
CASES_ROOT="${PACKFS_EC_CASES_ROOT:-$ROOT/cases}"
DATA_ROOT="${DATA_ROOT%/}"
SOURCE_ROOT="${SOURCE_ROOT%/}"
CASES_ROOT="${CASES_ROOT%/}"

PG_CONTAINER="${PACKFS_EC_PG_CONTAINER:-packfs-ec-pg}"
PG_PORT="${PACKFS_EC_PG_PORT:-55432}"
PG_USER="${PACKFS_EC_PG_USER:-packfs}"
PG_PASSWORD="${PACKFS_EC_PG_PASSWORD:-changeme}"
PG_VOLUME="${PACKFS_EC_PG_VOLUME:-packfs-ec-pgdata}"
PG_DB_PREFIX="${PACKFS_EC_PG_DB_PREFIX:-packfs_ec_s}"
PG_IMAGE="${PACKFS_EC_PG_IMAGE:-}"
CLI_IMAGE="${PACKFS_CLI_IMAGE:-}"

SHARD_MAX_BYTES="${PACKFS_EC_SHARD_MAX_BYTES:-100000000000}"
DEFAULT_SIZES=(25 50 100 200)

log() { printf '==> %s\n' "$*" >&2; }
warn() { printf 'WARN: %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

require_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "缺少命令: $1"
}

image_exists() {
    docker image inspect "$1" >/dev/null 2>&1
}

detect_cli_image() {
    if [ -n "$CLI_IMAGE" ]; then
        image_exists "$CLI_IMAGE" || die "CLI 镜像不存在: $CLI_IMAGE"
        printf '%s\n' "$CLI_IMAGE"
        return 0
    fi
    local img
    for img in packfs/cli:latest packfs/webui:local; do
        if image_exists "$img"; then
            printf '%s\n' "$img"
            return 0
        fi
    done
    die "未找到 packfs CLI 镜像；请构建 packfs/cli:latest 或 packfs/webui:local"
}

detect_pg_image() {
    if [ -n "$PG_IMAGE" ]; then
        image_exists "$PG_IMAGE" || die "PostgreSQL 镜像不存在: $PG_IMAGE"
        printf '%s\n' "$PG_IMAGE"
        return 0
    fi
    local img
    for img in packfs/database:local postgres:18.3; do
        if image_exists "$img"; then
            printf '%s\n' "$img"
            return 0
        fi
    done
    die "未找到 PostgreSQL 镜像；请构建 packfs/database:local 或加载 postgres:18.3"
}

resolve_images() {
    CLI_IMAGE=$(detect_cli_image)
    PG_IMAGE=$(detect_pg_image)
    log "CLI 镜像: $CLI_IMAGE"
    log "PG 镜像: $PG_IMAGE"
}

ensure_pg() {
    local image="$1"
    if docker inspect "$PG_CONTAINER" >/dev/null 2>&1; then
        if [ "$(docker inspect -f '{{.State.Running}}' "$PG_CONTAINER")" != "true" ]; then
            log "启动已有 PostgreSQL 容器: $PG_CONTAINER"
            docker start "$PG_CONTAINER" >/dev/null
        else
            log "复用已运行的 PostgreSQL 容器: $PG_CONTAINER"
        fi
    else
        local args=(
            run -d
            --name "$PG_CONTAINER"
            -p "127.0.0.1:${PG_PORT}:5432"
            -e "POSTGRES_DB=packfs"
            -e "POSTGRES_USER=$PG_USER"
            -e "POSTGRES_PASSWORD=$PG_PASSWORD"
            -v "$PG_VOLUME:/var/lib/postgresql"
        )
        case "$image" in
            *database*)
                ;;
            *)
                # Plain postgres image: apply the arcset schema on first init.
                args+=(-v "$REPO_ROOT/build/postgres/arcset_schema.sql:/docker-entrypoint-initdb.d/00-arcset.sql:ro")
                ;;
        esac
        args+=("$image")
        log "启动 PostgreSQL 容器: $PG_CONTAINER -> 127.0.0.1:${PG_PORT}"
        docker "${args[@]}" >/dev/null
    fi

    local i
    for i in $(seq 1 60); do
        if docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -tAc 'select 1' >/dev/null 2>&1; then
            # Ensure the default database exists and has the schema. This is
            # idempotent and also repairs a volume initialized without it.
            if ! docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -tAc \
                "select 1 from pg_database where datname='packfs'" 2>/dev/null | grep -q 1; then
                docker exec "$PG_CONTAINER" createdb -U "$PG_USER" packfs >/dev/null
            fi
            docker exec -e PGOPTIONS='-c client_min_messages=warning' -i "$PG_CONTAINER" \
                psql -U "$PG_USER" -d packfs -v ON_ERROR_STOP=1 -q \
                < "$REPO_ROOT/build/postgres/arcset_schema.sql"
            return 0
        fi
        sleep 1
    done
    die "PostgreSQL 未就绪: $PG_CONTAINER"
}

stage_source() {
    local size="$1"
    local src="$DATA_ROOT/S${size}g"
    local dst="$SOURCE_ROOT/S${size}g"

    [ -d "$src" ] || return 2

    local files=()
    local d f
    for d in "$src"/[0-9][0-9]; do
        [ -d "$d" ] || continue
        for f in "$d"/*D-*.bin; do
            [ -f "$f" ] || continue
            files+=("$f")
        done
    done
    [ "${#files[@]}" -eq 8 ] || die "S${size}g 期望 8 个 DATA 文件，实际 ${#files[@]}"

    # Build a clean staging tree first. The destination only contains hard
    # links generated by this function; it is safe to replace.
    local tmp="$SOURCE_ROOT/.S${size}g.tmp.$$"
    rm -rf -- "$tmp"
    mkdir -p "$tmp"

    local rel dstf sz total=0
    for f in "${files[@]}"; do
        rel="${f#"$src/"}"
        dstf="$tmp/$rel"
        mkdir -p "$(dirname "$dstf")"
        if ! ln "$f" "$dstf" 2>/dev/null; then
            cp --reflink=auto "$f" "$dstf" 2>/dev/null || cp "$f" "$dstf"
        fi
        sz=$(stat -c '%s' "$dstf")
        [ "$sz" -gt 0 ] || die "空文件: $dstf"
        total=$((total + sz))
    done

    case "$dst" in
        "$SOURCE_ROOT"/S[0-9]*g) ;;
        *) die "拒绝替换非预期 staging 目录: $dst" ;;
    esac
    rm -rf -- "$dst"
    mv -- "$tmp" "$dst"
    log "S${size}g: 8 个文件，$((total / 1000000000)) GB staged -> $dst"
}

usage_setup() {
    cat <<'EOF'
用法: setup.sh [SIZE ...]

准备 dcu 环境：选择镜像、启动独立 PostgreSQL、为指定档位建立干净 source
硬链接。SIZE 默认 25 50 100 200。

环境变量：
  PACKFS_EC_ROOT          根目录，默认 /home/kaichao/packfs-ec-test
  PACKFS_EC_DATA_ROOT     源数据目录，默认 $PACKFS_EC_ROOT/arcsets
  PACKFS_EC_SOURCE_ROOT   staging 目录，默认 $PACKFS_EC_ROOT/source
  PACKFS_EC_CASES_ROOT    用例目录，默认 $PACKFS_EC_ROOT/cases
  PACKFS_CLI_IMAGE        packfs CLI 镜像，默认自动选择
  PACKFS_EC_PG_IMAGE      PostgreSQL 镜像，默认自动选择
  PACKFS_EC_PG_PORT       PostgreSQL 端口，默认 55432
EOF
}

setup_main() {
    local sizes=()
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -h|--help)
                usage_setup
                return 0
                ;;
            [0-9]*)
                sizes+=("$1")
                shift
                ;;
            *)
                die "未知参数: $1"
                ;;
        esac
    done
    if [ "${#sizes[@]}" -eq 0 ]; then
        sizes=("${DEFAULT_SIZES[@]}")
    fi

    require_cmd docker
    require_cmd jq
    require_cmd stat
    [ -f "$REPO_ROOT/build/postgres/arcset_schema.sql" ] || \
        die "缺少 schema: $REPO_ROOT/build/postgres/arcset_schema.sql"

    resolve_images
    ensure_pg "$PG_IMAGE"

    mkdir -p "$SOURCE_ROOT" "$CASES_ROOT"
    local staged=0 size
    for size in "${sizes[@]}"; do
        if stage_source "$size"; then
            staged=$((staged + 1))
        else
            warn "跳过 S${size}g: $DATA_ROOT/S${size}g 不存在"
        fi
    done
    [ "$staged" -gt 0 ] || die "没有可用的源数据"

    log "setup 完成"
    cat >&2 <<EOF

CLI 镜像:  $CLI_IMAGE
PG 容器:   $PG_CONTAINER (127.0.0.1:$PG_PORT)
PG 数据卷: $PG_VOLUME
源目录:    $SOURCE_ROOT
用例目录:  $CASES_ROOT

下一步:
  sudo -v
  cd $REPO_ROOT
  bash examples/ec-bench/run-case.sh 25
EOF
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    setup_main "$@"
fi
