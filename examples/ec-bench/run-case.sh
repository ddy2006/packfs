#!/usr/bin/env bash
# Run one 8+4 EC case end to end and record performance metrics.
#
# For one source size:
#   1. prepare dataset + DATA shards + arcset placement
#   2. run stripe ec with GOMAXPROCS=1 and default, import EC metadata
#   3. run the old whole-arcset RS validate with GOMAXPROCS=1 and default
#      (historical; the current CLI requires --group/--stripe-seq)
#   4. delete one DATA shard, run stripe recover with GOMAXPROCS=1 and default,
#      import each recovered shard, then validate again
#
# Results are appended to <case>/results.csv; raw samples and command logs are
# written under <case>/logs/<run-id>/.
#
# Usage:
#   run-case.sh 5 [--fresh] [--cleanup] [--no-drop-cache]   # 5GB smoke
#   run-case.sh 25 [--fresh] [--cleanup] [--no-drop-cache]
#              [--io-mode=stream|legacy] [--preload|--no-preload]
#
# --fresh         discard generated shard/arcset/meta/dataset files before starting
# --cleanup       remove generated files, keep logs and results.csv
# --no-drop-cache skip page-cache dropping (results may be warm-cache)
# --io-mode       data-plane implementation: stream (default) or legacy
# --preload       25/50/100 GB: hardlink source + shard preload; default auto
# --no-preload    force shard pack (200 GB is always pack)
#
# Run setup.sh first. Do not run this script via sudo; run `sudo -v` first so
# cold_start can drop page caches without prompting.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=setup.sh
source "$SCRIPT_DIR/setup.sh"

RUN_UID=$(id -u)
RUN_GID=$(id -g)

SIZE_GB=""
FRESH=0
CLEANUP=0
DROP_CACHES="${PACKFS_EC_DROP_CACHES:-1}"
IO_MODE="${PACKFS_EC_IO_MODE:-stream}"
PRELOAD="${PACKFS_EC_PRELOAD:-auto}"
VALIDATE_CHUNK="${PACKFS_EC_VALIDATE_CHUNK:-8MiB}"
RUN_ID=""
RUN_LOGS=""
CASE=""
SRC=""
DS_DB=""
SHARD_ROOT=""
ARC_ROOT=""
META=""
RESULTS=""
PG_DB=""
PG_URL=""
ARCSET_ID=""
EXPECTED_SHARDS=0
SOURCE_BYTES=0
TOTAL_INPUT_GB=0
POST_NOTE=""
LOST_PATH=""
LOGICAL_PATH=""
RECOVERED_PATH=""
EXPECTED_CHECKSUM=""
CURRENT_CID=""
CURRENT_MON=""
WARNED_NO_DROP=0

usage_run() {
    cat <<'EOF'
用法: run-case.sh <5|25|50|100|200> [--fresh] [--cleanup] [--no-drop-cache]
                   [--io-mode=stream|legacy] [--preload|--no-preload]

  --fresh         丢弃本档已生成的 shard/arcset/meta/dataset 文件后重跑；
                  保留 logs 和 results.csv
  --cleanup       删除本档 shard/arcset/meta/dataset 文件，保留 logs 和 results.csv
  --no-drop-cache 不清理 page cache，结果可能受热缓存影响
  --io-mode       数据面实现：stream（默认）或 legacy
  --preload       5/25/50/100GB 用硬链接 + shard preload 准备 DATA shard
  --no-preload    强制使用 shard pack（200GB 默认）
  --validate-chunk-size  validate 的 EC chunk size（默认 8MiB）

每档会使用独立的 PostgreSQL 数据库，例如 25GB 使用 packfs_ec_s25。
EOF
}

cleanup_runtime() {
    if [ -n "${CURRENT_MON:-}" ]; then
        kill "$CURRENT_MON" 2>/dev/null || true
    fi
    if [ -n "${CURRENT_CID:-}" ]; then
        docker rm -f "$CURRENT_CID" >/dev/null 2>&1 || true
    fi
}
trap cleanup_runtime EXIT INT TERM

run_cli() {
    local gmp="${1:-}"
    shift || true
    local env_args=()
    if [ -n "$gmp" ]; then
        env_args+=(-e "GOMAXPROCS=$gmp")
    fi
    docker run --rm --network host \
        --user "${RUN_UID}:${RUN_GID}" \
        -v "$ROOT:$ROOT" \
        -w "$ROOT" \
        -e "PACKFS_PG_URL=$PG_URL" \
        "${env_args[@]}" \
        --entrypoint packfs \
        "$CLI_IMAGE" "$@"
}

proc_snapshot() {
    local pid="$1"
    local rss=0 utime=0 stime=0 rchar=0 wchar=0 rbytes=0 wbytes=0

    if [ -r "/proc/$pid/status" ]; then
        rss=$(awk '/^VmHWM:/{print $2}' "/proc/$pid/status" 2>/dev/null || printf '0')
    fi

    local stats=(/proc/"$pid"/task/*/stat)
    if [ -e "${stats[0]}" ]; then
        local cpu
        cpu=$(awk '{line=$0; sub(/^.*\) /,"",line); split(line,a," "); u+=a[12]; s+=a[13]} END{printf "%d %d", u+0, s+0}' "${stats[@]}" 2>/dev/null || printf '0 0')
        utime="${cpu%% *}"
        stime="${cpu#* }"
    fi

    local ios=(/proc/"$pid"/task/*/io)
    if [ -e "${ios[0]}" ]; then
        local io
        io=$(awk '$1=="rchar:"{r+=$2} $1=="wchar:"{w+=$2} $1=="read_bytes:"{rb+=$2} $1=="write_bytes:"{wb+=$2} END{printf "%d %d %d %d", r+0, w+0, rb+0, wb+0}' "${ios[@]}" 2>/dev/null || printf '0 0 0 0')
        read -r rchar wchar rbytes wbytes <<< "$io"
    fi

    printf '%s %s %s %s %s %s %s\n' \
        "${rss:-0}" "${utime:-0}" "${stime:-0}" \
        "${rchar:-0}" "${wchar:-0}" "${rbytes:-0}" "${wbytes:-0}"
}

monitor_container() {
    local cid="$1"
    local out="$2"
    local pid=0 rss=0 utime=0 stime=0 rchar=0 wchar=0 rbytes=0 wbytes=0
    local running

    printf 'ts,pid,rss_kib,utime_ticks,stime_ticks,rchar,wchar,read_bytes,write_bytes\n' > "$out"
    while :; do
        pid=$(docker inspect -f '{{.State.Pid}}' "$cid" 2>/dev/null || printf '0')
        if [ "${pid:-0}" -gt 0 ] && [ -r "/proc/$pid/status" ]; then
            read -r rss utime stime rchar wchar rbytes wbytes < <(proc_snapshot "$pid")
            # The container's task may become a zombie at shutdown and expose
            # an all-zero snapshot; do not let that become the final sample.
            if [ "${utime:-0}" -ne 0 ] || [ "${stime:-0}" -ne 0 ] || \
                [ "${rchar:-0}" -ne 0 ] || [ "${wchar:-0}" -ne 0 ] || \
                [ "${rbytes:-0}" -ne 0 ] || [ "${wbytes:-0}" -ne 0 ]; then
                printf '%s,%s,%s,%s,%s,%s,%s,%s,%s\n' \
                    "$(date +%s)" "$pid" "$rss" "$utime" "$stime" \
                    "$rchar" "$wchar" "$rbytes" "$wbytes" >> "$out"
            fi
        fi
        running=$(docker inspect -f '{{.State.Running}}' "$cid" 2>/dev/null || printf 'false')
        [ "$running" = "true" ] || break
        sleep 1
    done
}

host_disk() {
    local dev
    dev=$(df -P "$ROOT" 2>/dev/null | awk 'NR==2 {print $1}')
    dev="${dev#/dev/}"
    case "$dev" in
        nvme*|mmcblk*) dev="${dev%p[0-9]*}" ;;
        sd*|vd*|xvd*) dev="${dev%[0-9]*}" ;;
    esac

    local line r=0 w=0
    if [ -r /proc/diskstats ]; then
        line=$(awk -v d="$dev" '$3==d {print $6, $10; exit}' /proc/diskstats)
        if [ -n "$line" ]; then
            read -r r w <<< "$line"
        fi
    fi
    printf '%s %s\n' "${r:-0}" "${w:-0}"
}

cold_start() {
    local label="$1"
    sync
    if [ "$DROP_CACHES" = "1" ]; then
        if [ "$(id -u)" -eq 0 ]; then
            printf '3' > /proc/sys/vm/drop_caches
        elif command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
            sudo -n sh -c 'printf 3 > /proc/sys/vm/drop_caches'
        elif command -v sudo >/dev/null 2>&1 && [ -t 0 ]; then
            printf '需要 sudo 清理 page cache，请输入密码: ' >&2
            sudo sh -c 'printf 3 > /proc/sys/vm/drop_caches'
        else
            if [ "$WARNED_NO_DROP" -eq 0 ]; then
                warn "无法清理 page cache；结果可能是热缓存。先执行 sudo -v，或加 --no-drop-cache。"
                WARNED_NO_DROP=1
            fi
        fi
        sleep 2
    fi
    mkdir -p "$RUN_LOGS"
    printf '%s %s\n' "$label" "$(date +%s%N)" >> "$RUN_LOGS/events.log"
}

write_results_header() {
    if [ ! -f "$RESULTS" ]; then
        printf '%s\n' \
            'size_gb,total_input_gb,operation,gmp,wall_s,user_s,sys_s,cpu_pct,peak_rss_mib,rchar_gb,wchar_gb,read_bytes_gb,write_bytes_gb,read_mbps,write_mbps,status,notes,run_id' \
            > "$RESULTS"
    fi
}

post_recovery() {
    [ -f "$RECOVERED_PATH" ] || {
        warn "恢复文件不存在: $RECOVERED_PATH"
        return 1
    }
    checksum=$(b3sum "$RECOVERED_PATH" | awk '{print $1}')
    POST_NOTE="recovered_checksum=$checksum"
    if [ -n "$EXPECTED_CHECKSUM" ] && [ "$EXPECTED_CHECKSUM" != "null" ] && [ "$checksum" != "$EXPECTED_CHECKSUM" ]; then
        warn "恢复 checksum 不匹配: expected=$EXPECTED_CHECKSUM actual=$checksum"
        return 1
    fi
    return 0
}

run_measured() {
    local op="$1"
    local gmp="$2"
    local post="$3"
    shift 3
    if [ "${1:-}" = "--" ]; then
        shift
    fi

    local label="${op}-${gmp}"
    local samples="$RUN_LOGS/samples-${label}.csv"
    local stdout="$RUN_LOGS/${label}.stdout.log"
    local stderr="$RUN_LOGS/${label}.stderr.log"
    local name="packfs-ec-${op}-${gmp}-$$-${RANDOM}"
    local env_args=()
    if [ "$gmp" != "default" ]; then
        env_args+=(-e "GOMAXPROCS=$gmp")
    fi

    POST_NOTE=""
    sync
    local dev_before dev_after
    dev_before=$(host_disk)
    cold_start "$label"

    local start_ns end_ns
    start_ns=$(date +%s%N)
    local cid
    if ! cid=$(docker run -d --name "$name" --network host \
        --user "${RUN_UID}:${RUN_GID}" \
        -v "$ROOT:$ROOT" \
        -w "$ROOT" \
        -e "PACKFS_PG_URL=$PG_URL" \
        "${env_args[@]}" \
        --entrypoint packfs \
        "$CLI_IMAGE" "$@" 2>"$stderr"); then
        warn "启动容器失败: $label"
        return 1
    fi
    CURRENT_CID="$cid"
    monitor_container "$cid" "$samples" &
    CURRENT_MON=$!

    local rc=0
    rc=$(docker wait "$cid") || rc=$?
    end_ns=$(date +%s%N)
    wait "$CURRENT_MON" 2>/dev/null || true
    CURRENT_MON=""
    docker logs "$cid" >"$stdout" 2>>"$stderr" || true
    docker rm -f "$cid" >/dev/null 2>&1 || true
    CURRENT_CID=""

    # Flush dirty pages before reading host disk counters. This sync is not
    # included in wall_s; sync_s is recorded in notes.
    local sync_start sync_end sync_s
    sync_start=$(date +%s%N)
    sync
    sync_end=$(date +%s%N)
    sync_s=$(awk -v s="$sync_start" -v e="$sync_end" 'BEGIN{printf "%.3f", (e-s)/1000000000}')
    dev_after=$(host_disk)

    local wall_s
    wall_s=$(awk -v s="$start_ns" -v e="$end_ns" 'BEGIN{printf "%.3f", (e-s)/1000000000}')
    local clk
    clk=$(getconf CLK_TCK)

    local peak_rss=0 first="" last=""
    if [ -s "$samples" ]; then
        peak_rss=$(awk -F, 'NR>1 && $3>m {m=$3} END{print m+0}' "$samples")
        first=$(awk -F, 'NR>1 && ($4+$5+$6+$7+$8+$9)>0 {print; exit}' "$samples")
        last=$(awk -F, 'NR>1 && ($4+$5+$6+$7+$8+$9)>0 {row=$0} END{if (row!="") print row}' "$samples")
    fi

    local f_utime=0 f_stime=0 f_rchar=0 f_wchar=0 f_rbytes=0 f_wbytes=0
    if [ -n "$first" ]; then
        local a b c
        IFS=, read -r a b c f_utime f_stime f_rchar f_wchar f_rbytes f_wbytes <<< "$first"
    fi
    local l_utime=0 l_stime=0 l_rchar=0 l_wchar=0 l_rbytes=0 l_wbytes=0
    if [ -n "$last" ]; then
        local a b c
        IFS=, read -r a b c l_utime l_stime l_rchar l_wchar l_rbytes l_wbytes <<< "$last"
    fi

    local du=$((l_utime - f_utime))
    local ds=$((l_stime - f_stime))
    [ "$du" -ge 0 ] || du=0
    [ "$ds" -ge 0 ] || ds=0

    local user_s sys_s cpu_pct
    user_s=$(awk -v t="$du" -v c="$clk" 'BEGIN{printf "%.3f", t/c}')
    sys_s=$(awk -v t="$ds" -v c="$clk" 'BEGIN{printf "%.3f", t/c}')
    cpu_pct=$(awk -v u="$du" -v s="$ds" -v c="$clk" -v w="$wall_s" \
        'BEGIN{if (w > 0) printf "%.1f", (u+s)/c/w*100; else print "0"}')

    local rchar=$((l_rchar - f_rchar))
    local wchar=$((l_wchar - f_wchar))
    local rbytes=$((l_rbytes - f_rbytes))
    local wbytes=$((l_wbytes - f_wbytes))
    [ "$rchar" -ge 0 ] || rchar=0
    [ "$wchar" -ge 0 ] || wchar=0
    [ "$rbytes" -ge 0 ] || rbytes=0
    [ "$wbytes" -ge 0 ] || wbytes=0

    local rchar_gb wchar_gb read_bytes_gb write_bytes_gb read_mbps write_mbps peak_rss_mib
    rchar_gb=$(awk -v b="$rchar" 'BEGIN{printf "%.3f", b/1000000000}')
    wchar_gb=$(awk -v b="$wchar" 'BEGIN{printf "%.3f", b/1000000000}')
    read_bytes_gb=$(awk -v b="$rbytes" 'BEGIN{printf "%.3f", b/1000000000}')
    write_bytes_gb=$(awk -v b="$wbytes" 'BEGIN{printf "%.3f", b/1000000000}')
    read_mbps=$(awk -v b="$rbytes" -v w="$wall_s" 'BEGIN{if (w > 0) printf "%.1f", b/1000000/w; else print "0"}')
    write_mbps=$(awk -v b="$wbytes" -v w="$wall_s" 'BEGIN{if (w > 0) printf "%.1f", b/1000000/w; else print "0"}')
    peak_rss_mib=$(awk -v k="$peak_rss" 'BEGIN{printf "%.1f", k/1024}')

    local d_rs=0 d_ws=0 a_rs=0 a_ws=0
    read -r d_rs d_ws <<< "$dev_before"
    read -r a_rs a_ws <<< "$dev_after"
    local disk_read_bytes=$(( (a_rs - d_rs) * 512 ))
    local disk_write_bytes=$(( (a_ws - d_ws) * 512 ))
    [ "$disk_read_bytes" -ge 0 ] || disk_read_bytes=0
    [ "$disk_write_bytes" -ge 0 ] || disk_write_bytes=0
    local disk_read_gb disk_write_gb disk_read_mbps disk_write_mbps
    local denom
    denom=$(awk -v w="$wall_s" -v s="$sync_s" 'BEGIN{printf "%.3f", w+s}')
    disk_read_gb=$(awk -v b="$disk_read_bytes" 'BEGIN{printf "%.3f", b/1000000000}')
    disk_write_gb=$(awk -v b="$disk_write_bytes" 'BEGIN{printf "%.3f", b/1000000000}')
    disk_read_mbps=$(awk -v b="$disk_read_bytes" -v w="$denom" 'BEGIN{if (w > 0) printf "%.1f", b/1000000/w; else print "0"}')
    disk_write_mbps=$(awk -v b="$disk_write_bytes" -v w="$denom" 'BEGIN{if (w > 0) printf "%.1f", b/1000000/w; else print "0"}')

    local status="ok"
    local failed=0
    if [ "$rc" -ne 0 ]; then
        status="FAIL:$rc"
        failed=1
    elif [ -n "$post" ]; then
        if ! "$post"; then
            status="FAIL:post"
            failed=1
        fi
    fi

    local notes="io_mode=$IO_MODE;preload=$PRELOAD;sync_s=$sync_s;disk_read_gb=$disk_read_gb;disk_write_gb=$disk_write_gb;disk_read_mbps=$disk_read_mbps;disk_write_mbps=$disk_write_mbps"
    if [ -n "$POST_NOTE" ]; then
        notes="$notes;$POST_NOTE"
    fi

    printf '%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s\n' \
        "$SIZE_GB" "$TOTAL_INPUT_GB" "$op" "$gmp" \
        "$wall_s" "$user_s" "$sys_s" "$cpu_pct" "$peak_rss_mib" \
        "$rchar_gb" "$wchar_gb" "$read_bytes_gb" "$write_bytes_gb" \
        "$read_mbps" "$write_mbps" "$status" "$notes" "$RUN_ID" \
        >> "$RESULTS"

    log "$op GOMAXPROCS=$gmp wall=${wall_s}s cpu=${cpu_pct}% rss=${peak_rss_mib}MiB read=${read_mbps}MB/s write=${write_mbps}MB/s status=$status"
    if [ "$failed" -ne 0 ]; then
        return 1
    fi
    return 0
}

reset_pg_db() {
    docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -v ON_ERROR_STOP=1 -tAc \
        "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$PG_DB' AND pid <> pg_backend_pid();" \
        >/dev/null 2>&1 || true
    docker exec "$PG_CONTAINER" dropdb -U "$PG_USER" --if-exists "$PG_DB" >/dev/null
}

create_pg_db() {
    docker exec "$PG_CONTAINER" createdb -U "$PG_USER" "$PG_DB"
    docker exec -e PGOPTIONS='-c client_min_messages=warning' -i "$PG_CONTAINER" \
        psql -U "$PG_USER" -d "$PG_DB" -v ON_ERROR_STOP=1 -q \
        < "$REPO_ROOT/build/postgres/arcset_schema.sql"
}

prepare_case() {
    mkdir -p "$CASE" "$SHARD_ROOT" "$ARC_ROOT" "$META" "$RUN_LOGS"

    log "dataset create: $SRC"
    run_cli "" dataset create \
        --root-dir="$SRC" \
        --name="ec-S${SIZE_GB}g-8p4" \
        --dataset-db="$DS_DB" \
        --shard-root="$SHARD_ROOT" \
        --format=bin \
        --shard-max-bytes="$SHARD_MAX_BYTES" \
        --group-regex='^([0-9]{2})/' \
        --group-index=1 \
        --group-size=1 \
        --io-mode="$IO_MODE" \
        > "$RUN_LOGS/dataset-create.json" \
        2> "$RUN_LOGS/dataset-create.err"

    local shard_count dataset_uid
    shard_count=$(jq -r '.shard_count // empty' "$RUN_LOGS/dataset-create.json")
    dataset_uid=$(jq -r '.dataset_uid // empty' "$RUN_LOGS/dataset-create.json")
    [ -n "$shard_count" ] || die "dataset create 未返回 shard_count"
    [ -n "$dataset_uid" ] || die "dataset create 未返回 dataset_uid"
    [ "$shard_count" -eq "$EXPECTED_SHARDS" ] || \
        die "S${SIZE_GB}g 期望 ${EXPECTED_SHARDS} 个 shard，实际 ${shard_count}"

    local seq mdir
    if [ "$PRELOAD" = "1" ]; then
        local src_files=()
        while IFS= read -r f; do
            src_files+=("$f")
        done < <(find "$SRC" -mindepth 2 -maxdepth 2 -type f -name '*D-*.bin' | sort)
        [ "${#src_files[@]}" -eq "$shard_count" ] || \
            die "preload 需要源文件数=shard_count，实际 files=${#src_files[@]} shards=$shard_count"

        for seq in $(seq 0 $((shard_count - 1))); do
            mdir="$META/$seq"
            mkdir -p "$mdir"
            local target="$SHARD_ROOT/$(printf '%04d.bin' "$seq")"
            rm -f -- "$target"
            if ! ln -- "${src_files[$seq]}" "$target" 2>/dev/null; then
                cp --reflink=auto -- "${src_files[$seq]}" "$target" 2>/dev/null || \
                    cp -- "${src_files[$seq]}" "$target"
            fi
            log "shard preload: seq=$seq source=${src_files[$seq]}"
            run_cli "" shard preload \
                --dataset-db="$DS_DB" \
                --dataset-seq="$seq" \
                --source-path="$target" \
                --metadata-out="$mdir" \
                > "$RUN_LOGS/preload-$seq.json" \
                2> "$RUN_LOGS/preload-$seq.err"
            run_cli "" dataset import-shard \
                --dataset-db="$DS_DB" \
                --metadata-dir="$mdir" \
                > "$RUN_LOGS/import-$seq.json" \
                2> "$RUN_LOGS/import-$seq.err"
        done
    else
        for seq in $(seq 0 $((shard_count - 1))); do
            mdir="$META/$seq"
            mkdir -p "$mdir"
            log "shard pack: seq=$seq"
            run_cli "" shard pack \
                --dataset-db="$DS_DB" \
                --dataset-seq="$seq" \
                --io-mode="$IO_MODE" \
                --metadata-out="$mdir" \
                > "$RUN_LOGS/pack-$seq.json" \
                2> "$RUN_LOGS/pack-$seq.err"
            run_cli "" dataset import-shard \
                --dataset-db="$DS_DB" \
                --metadata-dir="$mdir" \
                > "$RUN_LOGS/import-$seq.json" \
                2> "$RUN_LOGS/import-$seq.err"
        done
    fi

    run_cli "" dataset mark-built --dataset-db="$DS_DB" --io-mode="$IO_MODE" \
        > "$RUN_LOGS/mark-built.json" \
        2> "$RUN_LOGS/mark-built.err"

    log "arcset create: 8+4"
    run_cli "" arcset create \
        --name="ec-S${SIZE_GB}g-8p4" \
        --target-root="$ARC_ROOT" \
        --ec=8+4 \
        --groups=1 \
        --layout=raid3 \
        --partition-width=2 \
        --seq-width=3 \
        --partition-capacity=1TB \
        --shard-max-bytes="$SHARD_MAX_BYTES" \
        > "$RUN_LOGS/arcset-create.json" \
        2> "$RUN_LOGS/arcset-create.err"

    ARCSET_ID=$(jq -r '.arcset_id // empty' "$RUN_LOGS/arcset-create.json")
    [ -n "$ARCSET_ID" ] || die "arcset create 未返回 arcset_id"
    printf '%s\n' "$ARCSET_ID" > "$CASE/arcset-id"

    run_cli "" arcset append --id="$ARCSET_ID" --dataset-db="$DS_DB" \
        > "$RUN_LOGS/arcset-append.json" \
        2> "$RUN_LOGS/arcset-append.err"

    local imported=0 n
    for seq in $(seq 0 $((shard_count - 1))); do
        run_cli "" arcset import-data-shard --id="$ARCSET_ID" \
            --dataset-uid="$dataset_uid" --dataset-seq="$seq" \
            > "$RUN_LOGS/import-data-shard-$seq.json" \
            2> "$RUN_LOGS/import-data-shard-$seq.err"
        n=$(jq -r '.imported // 0' "$RUN_LOGS/import-data-shard-$seq.json")
        imported=$((imported + n))
    done
    [ "$imported" = "$shard_count" ] || \
        warn "arcset import-data-shard imported=$imported, shard_count=$shard_count"

    log "准备完成: shards=$shard_count arcset_id=$ARCSET_ID"
}

refresh_lost_info() {
    run_cli "" shard path \
        --arcset-id="$ARCSET_ID" \
        --group=0 --stripe-seq=0 --pos=0 --json \
        > "$RUN_LOGS/shard-path.json" \
        2> "$RUN_LOGS/shard-path.err"

    LOGICAL_PATH=$(jq -r '.[0].logical_path // empty' "$RUN_LOGS/shard-path.json")
    EXPECTED_CHECKSUM=$(jq -r '.[0].checksum // empty' "$RUN_LOGS/shard-path.json")
    LOST_PATH=$(jq -r '.[0].replicas[] | select(.available) | .path' "$RUN_LOGS/shard-path.json" | head -1)

    [ -n "$LOGICAL_PATH" ] || die "无法解析 lost shard 的 logical_path"
    if [ -z "$LOST_PATH" ]; then
        # The original dataset replica is the expected first copy. This
        # fallback is only used when no replica is currently available.
        LOST_PATH="$SHARD_ROOT/$LOGICAL_PATH"
    fi
    RECOVERED_PATH="$ARC_ROOT/$LOGICAL_PATH"
}

recover_once() {
    local gmp="$1"
    local meta="$2"

    refresh_lost_info
    log "删除 DATA shard: $LOST_PATH"
    rm -f -- "$LOST_PATH" "$RECOVERED_PATH"

    run_measured recover "$gmp" post_recovery -- stripe recover \
        --arcset-id="$ARCSET_ID" \
        --group=0 --stripe-seq=0 \
        --ec-chunk-size=8MiB \
        --io-mode="$IO_MODE" \
        --metadata-out="$meta"

    run_cli "" arcset import-recovered --id="$ARCSET_ID" --metadata-dir="$meta" \
        > "$RUN_LOGS/import-recovered-$gmp.json" \
        2> "$RUN_LOGS/import-recovered-$gmp.err"
}

prepare_results() {
    local f name
    for f in "$SRC"/[0-9][0-9]/*D-*.bin; do
        [ -f "$f" ] || continue
        name=$(stat -c '%s' "$f")
        SOURCE_BYTES=$((SOURCE_BYTES + name))
    done
    TOTAL_INPUT_GB=$(awk -v b="$SOURCE_BYTES" 'BEGIN{printf "%.3f", b/1000000000}')
    write_results_header
}

run_case_main() {
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -h|--help)
                usage_run
                return 0
                ;;
            --fresh)
                FRESH=1
                shift
                ;;
            --cleanup)
                CLEANUP=1
                shift
                ;;
            --no-drop-cache)
                DROP_CACHES=0
                shift
                ;;
            --preload)
                PRELOAD=1
                shift
                ;;
            --no-preload)
                PRELOAD=0
                shift
                ;;
            --io-mode=*)
                IO_MODE="${1#--io-mode=}"
                shift
                ;;
            --io-mode)
                [ "$#" -ge 2 ] || die "--io-mode 需要参数"
                IO_MODE="$2"
                shift 2
                ;;
            --validate-chunk-size=*)
                VALIDATE_CHUNK="${1#--validate-chunk-size=}"
                shift
                ;;
            --validate-chunk-size)
                [ "$#" -ge 2 ] || die "--validate-chunk-size 需要参数"
                VALIDATE_CHUNK="$2"
                shift 2
                ;;
            5|25|50|100|200)
                [ -z "$SIZE_GB" ] || die "只能指定一个档位"
                SIZE_GB="$1"
                shift
                ;;
            *)
                die "未知参数: $1"
                ;;
        esac
    done
    [ -n "$SIZE_GB" ] || {
        usage_run
        exit 2
    }

    case "$IO_MODE" in
        stream|legacy) ;;
        *) die "无效 --io-mode: $IO_MODE（可选 stream/legacy）" ;;
    esac
    case "$PRELOAD" in
        auto)
            if [ "$SIZE_GB" -eq 200 ]; then PRELOAD=0; else PRELOAD=1; fi
            ;;
        0|1) ;;
        *) die "无效 PACKFS_EC_PRELOAD: $PRELOAD（可选 auto/0/1）" ;;
    esac
    if [ "$PRELOAD" -eq 1 ] && [ "$SIZE_GB" -eq 200 ]; then
        die "200GB 档每个源文件拆成两个 shard，不能直接 preload；请用 --no-preload"
    fi

    CASE="$CASES_ROOT/S${SIZE_GB}g-8p4"
    SRC="$SOURCE_ROOT/S${SIZE_GB}g"
    DS_DB="$CASE/dataset.db"
    SHARD_ROOT="$CASE/shard"
    ARC_ROOT="$CASE/arcset"
    META="$CASE/meta"
    RESULTS="$CASE/results.csv"
    PG_DB="${PG_DB_PREFIX}${SIZE_GB}"
    PG_URL="postgres://${PG_USER}:${PG_PASSWORD}@127.0.0.1:${PG_PORT}/${PG_DB}?sslmode=disable"
    if [ "$SIZE_GB" -eq 200 ]; then
        EXPECTED_SHARDS=16
    else
        EXPECTED_SHARDS=8
    fi

    if [ "$CLEANUP" -eq 1 ]; then
        local before=""
        if [ -d "$CASE" ]; then
            before=$(du -sh "$CASE" 2>/dev/null | awk '{print $1}')
            rm -rf -- "$CASE/shard" "$CASE/arcset" "$CASE/meta"
            rm -f -- "$CASE/dataset.db" "$CASE"/dataset.db-* "$CASE/arcset-id"
            log "已清理 $CASE 的 shard/arcset/meta/dataset（清理前 $before）；保留 logs 和 results.csv"
        else
            log "没有用例目录: $CASE"
        fi
        return 0
    fi

    [ "$(id -u)" -ne 0 ] || die "不要用 root 运行本脚本；先执行 sudo -v，再用普通用户运行"
    require_cmd docker
    require_cmd jq
    require_cmd b3sum
    require_cmd stat
    require_cmd getconf
    [ -f "$REPO_ROOT/build/postgres/arcset_schema.sql" ] || \
        die "缺少 schema: $REPO_ROOT/build/postgres/arcset_schema.sql"
    [ -d "$SRC" ] || die "源目录不存在: $SRC；先运行 setup.sh"

    local nfiles
    nfiles=$(find "$SRC" -mindepth 2 -maxdepth 2 -type f -name '*D-*.bin' | wc -l | tr -d ' ')
    [ "$nfiles" -eq 8 ] || die "S${SIZE_GB}g 期望 8 个源文件，实际 $nfiles"

    if [ -e "$DS_DB" ] || [ -d "$SHARD_ROOT" ] || [ -d "$ARC_ROOT" ] || [ -d "$META" ]; then
        [ "$FRESH" -eq 1 ] || die "用例已有生成数据: $CASE；加 --fresh 重跑，或先 --cleanup"
        rm -rf -- "$SHARD_ROOT" "$ARC_ROOT" "$META"
        rm -f -- "$DS_DB" "$CASE"/dataset.db-* "$CASE/arcset-id"
    fi

    resolve_images
    ensure_pg "$PG_IMAGE"

    # Every preparation starts with an empty per-size database. This avoids
    # unique-key conflicts when the same case is rerun.
    reset_pg_db
    create_pg_db

    RUN_ID="$(date '+%Y%m%d-%H%M%S')-$$"
    RUN_LOGS="$CASE/logs/$RUN_ID"
    mkdir -p "$RUN_LOGS" "$SHARD_ROOT" "$ARC_ROOT" "$META" "$CASES_ROOT"
    prepare_results

    {
        echo "run_id=$RUN_ID"
        echo "date=$(date '+%Y-%m-%dT%H:%M:%S%z')"
        echo "size_gb=$SIZE_GB source=$SRC total_input_gb=$TOTAL_INPUT_GB"
        echo "shard_max_bytes=$SHARD_MAX_BYTES expected_shards=$EXPECTED_SHARDS"
        echo "cli_image=$CLI_IMAGE pg_image=$PG_IMAGE pg_container=$PG_CONTAINER pg_port=$PG_PORT"
        echo "io_mode=$IO_MODE preload=$PRELOAD drop_caches=$DROP_CACHES"
        free -h || true
        df -h "$ROOT" || true
        uptime || true
    } > "$RUN_LOGS/env.log" 2>&1

    log "case=$CASE run_id=$RUN_ID"
    prepare_case

    run_measured gen 1 "" -- stripe ec \
        --arcset-id="$ARCSET_ID" \
        --group=0 --stripe-seq=0 \
        --ec-chunk-size=8MiB \
        --io-mode="$IO_MODE" \
        --metadata-out="$META/ec-1core"

    run_measured gen default "" -- stripe ec \
        --arcset-id="$ARCSET_ID" \
        --group=0 --stripe-seq=0 \
        --ec-chunk-size=8MiB \
        --io-mode="$IO_MODE" \
        --metadata-out="$META/ec-default"

    run_cli "" arcset import-parity --id="$ARCSET_ID" --metadata-dir="$META/ec-default" \
        > "$RUN_LOGS/import-ec.json" \
        2> "$RUN_LOGS/import-ec.err"

    run_measured validate 1 "" -- stripe validate --arcset-id="$ARCSET_ID" --group=0 --stripe-seq=0
    run_measured validate default "" -- stripe validate --arcset-id="$ARCSET_ID" --group=0 --stripe-seq=0

    recover_once 1 "$META/recover-1core"
    recover_once default "$META/recover-default"

    log "最终校验"
    run_cli "" stripe validate --arcset-id="$ARCSET_ID" --group=0 --stripe-seq=0 \
        > "$RUN_LOGS/validate-final.json" \
        2> "$RUN_LOGS/validate-final.err"

    log "完成: $RESULTS"
    printf '%s\n' "--- results.csv ---" >&2
    tail -n 8 "$RESULTS" >&2 || true
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    run_case_main "$@"
fi
