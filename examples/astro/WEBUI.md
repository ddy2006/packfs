# WebUI 全流程（examples/astro）

用 WebUI 的 `full_pipeline` job 完成 dataset、自定义 shard plan、arcset、EC、校验和导出。原始数据和预生成的 plan 文件都放在宿主机可见目录，WebUI 直接读取。

| 项目 | 数量 |
|---|---:|
| 原始文件 | 1920 |
| DATA shard | 48 |
| stripe | 12 |
| EC shard | 24 |
| 总 shard | 72 |

`full_pipeline` 当前不包含 `shard unpack`、`stripe recover` 和 FUSE 挂载；文末给出 CLI 补充命令。

## 0. 目录约定

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export BIN="$ASTRO_DATA/bin"
export OUT="$ASTRO_DATA/webui"
export PLAN_TSV="$OUT/plan.tsv"

mkdir -p "$BIN" "$OUT"/{db,jobs,shard,arcset,meta,unpack}
```

## 1. 生成原始数据

```sh
DATA_ROOT="$RAW" bash "$REPO/examples/astro/simulate.sh" \
  "$REPO/examples/astro/dataset.def"

find "$RAW/dat/1177938016" -type f | wc -l
# 1920
```

每个文件只覆盖 1 秒：

```text
1177938016/1177938016_1177940019_ch133.dat
```

## 2. 生成应用 plan

```sh
python3 "$REPO/examples/astro/gen-plan.py" \
  --def "$REPO/examples/astro/dataset.def" \
  --root-dir "$RAW/dat" \
  --output "$PLAN_TSV"

head -3 "$PLAN_TSV"
```

预期：

```text
# packfs-plan v1
shard_name	file_path	offset	size
1177940019_1177940058_ch133.tar.zst	1177938016/1177938016_1177940019_ch133.dat	0	0
```

plan 文件必须对 WebUI 进程可见，使用绝对路径。

## 3. PostgreSQL

```sh
docker rm -f packfs-pg-astro-webui >/dev/null 2>&1 || true
docker run -d --name packfs-pg-astro-webui \
  -e POSTGRES_DB=packfs \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_PASSWORD=changeme \
  -p 55435:5432 \
  postgres:18.3 >/dev/null

until docker exec packfs-pg-astro-webui psql -U packfs -d packfs -c 'select 1' >/dev/null 2>&1; do
  sleep 1
done

docker exec -i packfs-pg-astro-webui psql -U packfs -d packfs \
  < "$REPO/build/postgres/arcset_schema.sql"

export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:55435/packfs?sslmode=disable'
```

已有 PostgreSQL 时只需设置 `PACKFS_PG_URL`；旧库先执行 `packfs db migrate`。

## 4. 构建并启动 WebUI

```sh
go build -o "$BIN/packfs" ./cmd/cli
go build -o "$BIN/packfs-webui" ./cmd/webui

PACKFS_PG_URL="$PACKFS_PG_URL" "$BIN/packfs" db migrate
PACKFS_PG_URL="$PACKFS_PG_URL" "$BIN/packfs-webui" \
  --addr=127.0.0.1:8080 \
  --db-dir="$OUT/db" \
  --job-dir="$OUT/jobs" \
  --packfs-bin="$BIN/packfs"
```

浏览器打开 `http://127.0.0.1:8080`。8080 被占用时改成其他端口，例如 `18080`。

## 5. 在页面启动 job

进入 **Datasets**，点击 **New Pipeline**，按下表填写：

| 字段 | 值 |
|---|---|
| Job type | `full pipeline (dataset + arcset)` |
| Source root | `$RAW/dat` 的绝对路径 |
| Plan file | `$PLAN_TSV` 的绝对路径 |
| Dataset name | `1177938016` |
| Shard root | `$OUT/shard` 的绝对路径 |
| Format | `tar` |
| Compress | `zstd` |
| Shard max bytes | `10485760` |
| Verify checksum | `yes` |
| Export arcset.json | `yes` |
| Arcset name | `astro-webui`（可加时间戳） |
| Arcset target root | `$OUT/arcset` 的绝对路径 |
| Arcset EC | `4+2` |
| Arcset groups | `1` |
| Arcset layout | `raid3` |
| Partition capacity | `10GB` |
| Arcset shard max bytes | `10485760` |

不填 **Plan file** 时使用平台默认计划，shard 名为 `0000.tar`；本例填 `$PLAN_TSV`。`New Dataset` 表单同样可以填该字段。

点击 **Start**，Job 抽屉会显示步骤时间线和日志。

## 6. 预期结果

Job 状态为 `succeeded`，结果中 `status=completed`，包含 `dataset_uid`、`sqlite_path`、`arcset_id`、`dataset_key`。

步骤顺序：

```text
dataset.create
dataset.pack
dataset.import
dataset.mark_built
dataset.verify
arcset.create
arcset.append
arcset.import_data
stripe.pad
arcset.import_pad
stripe.ec
arcset.import_ec
stripe.validate
arcset.complete
arcset.export
```

产物：

```text
$OUT/db/<dataset_uid>.db
$OUT/shard/1177940019_1177940058_ch133.tar.zst ...    # 48 个
$OUT/arcset/<partition>/...
$OUT/arcset/arcset.json
```

页面验收：Datasets 中 dataset 为 `built`、48 个 shard；Arcsets 中 arcset 为 `completed`；Arcset 详情中 DATA 48、EC 24、PAD 0，12 个 stripe 均为 `ec_ready`。

## 7. 等价的 API 调用

没有浏览器时可以用 API 跑同一条 job。以下命令在另一个终端执行，变量沿用第 0 节：

```sh
cat > "$OUT/job.json" <<EOF
{
  "type": "full_pipeline",
  "root_dir": "$RAW/dat",
  "plan_file": "$PLAN_TSV",
  "name": "1177938016",
  "shard_root": "$OUT/shard",
  "format": "tar",
  "compress": "zstd",
  "shard_max_bytes": 10485760,
  "verify_checksum": true,
  "export": true,
  "arcset": {
    "name": "astro-webui-$(date +%s)",
    "target_root": "$OUT/arcset",
    "ec": "4+2",
    "groups": 1,
    "layout": "raid3",
    "partition_width": 2,
    "seq_width": 3,
    "partition_capacity": "10GB",
    "shard_max_bytes": 10485760
  }
}
EOF

JOB_ID=$(curl -sS -X POST http://127.0.0.1:8080/api/jobs \
  -H 'Content-Type: application/json' \
  --data-binary @"$OUT/job.json" |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["job_id"])')

echo "job_id=$JOB_ID"
curl -sS "http://127.0.0.1:8080/api/jobs/$JOB_ID"
```

轮询 `data.status`，直到 `succeeded` 或 `failed`。日志：

```sh
curl -sS "http://127.0.0.1:8080/api/jobs/$JOB_ID/logs?offset=0"
```

取得后续 CLI 需要的路径：

```sh
JOB_JSON=$(curl -sS "http://127.0.0.1:8080/api/jobs/$JOB_ID")
export SQLITE_PATH=$(printf '%s' "$JOB_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["sqlite_path"])')
export AS_ID=$(printf '%s' "$JOB_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["arcset_id"])')
```

## 8. 补充：unpack 与 recover（CLI）

以下步骤不属于 WebUI job，使用同版本 `packfs` CLI 执行。

```sh
export PACKFS="$BIN/packfs"

"$PACKFS" shard unpack --dataset-db="$SQLITE_PATH" --target-root="$OUT/unpack"
find "$OUT/unpack" -type f | wc -l
# 1920
```

恢复演练：

```sh
LOST_LINE=$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --tsv |
    awk -F'\t' '$2=="DATA" && $11=="true" {print $1"\t"$12; exit}'
)
LOST_PATH=${LOST_LINE%%$'\t'*}
LOST_FILE=${LOST_LINE#*$'\t'}
rm -f "$LOST_FILE"

read -r LOST_G LOST_S <<<"$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for sh in json.load(sys.stdin):
    if sh["logical_path"] == sys.argv[1]:
        print(sh.get("group_no", 0), sh.get("stripe_seq", 0))
        break
' "$LOST_PATH"
)"

"$PACKFS" stripe recover --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$OUT/meta/recover"
"$PACKFS" arcset import-recovered --id="$AS_ID" --metadata-dir="$OUT/meta/recover"

"$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$OUT/meta/recover-ec"
"$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$OUT/meta/recover-ec"

"$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S"
"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$OUT/arcset"
```

恢复演练会删除 dataset 下的一个物理 DATA shard，恢复副本写到 `$OUT/arcset/$LOST_PATH`；逻辑 shard 仍为 48 个。

## 9. 清理

停止 WebUI 进程后：

```sh
docker rm -f packfs-pg-astro-webui >/dev/null 2>&1 || true
rm -rf "$OUT"
# $RAW 保留
```

## 常见问题

| 现象 | 原因 | 处理 |
|---|---|---|
| `plan file references unknown file` | plan.tsv 的 `file_path` 与扫描结果不一致 | 用 `$RAW/dat` 作为 `--root-dir` 重新生成 plan |
| `plan does not cover file` | 有源文件未出现在 plan.tsv | 修正 planner，确保覆盖全部文件 |
| `open plan file: no such file` | `Plan file` 路径不是绝对路径或 WebUI 不可见 | 使用绝对路径并确认权限 |
| arcset API 返回 503 | `PACKFS_PG_URL` 未设置或连接失败 | 设置正确 DSN，确认 PostgreSQL 可连 |
| `relation "t_arcset" does not exist` | 新库未导入 schema，或旧库未迁移 | 导入 `build/postgres/arcset_schema.sql`，旧库执行 `packfs db migrate` |
| `full_pipeline requires PostgreSQL` | 启动 WebUI 时没有 PG | 重启 WebUI 并设置 `PACKFS_PG_URL` |
| `root_dir must be an absolute path` | 表单填了相对路径 | 使用 `$RAW/dat` 的绝对路径 |
| `JOB_BUSY` | 已有 job 在运行 | 等当前 job 结束或取消 |
| job 成功但没有 `arcset.json` | 没有勾选导出 | 重新运行或单独执行 `arcset export` |
