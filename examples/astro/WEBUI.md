# WebUI 双 dataset 全流程（examples/astro）

用 WebUI 的 `full_pipeline` 完成 dataset 1 和 arcset（含 PAD/EC 与 `completed`），再用 `dataset_pipeline` 单独构建 dataset 2，然后在 Arcset 页面追加 dataset 2、逐 shard 导入 DATA，验证边界 PAD 被替换，最后由 CLI 重新生成 PAD/EC、WebUI API 导入并完成校验和导出。

| 项目 | 数量 |
|---|---:|
| dataset | 2（`1177938016`、`1371581520`） |
| 原始文件 | 3840 |
| DATA shard | 96 |
| stripe | 20 |
| EC shard | 40 |
| PAD shard | 4 |

WebUI 的一个 job 只处理一个 dataset。dataset 2 的追加和逐 shard 导入使用 Arcset API；PAD/EC 的数据面编码由 CLI 执行，WebUI 只负责导入元数据和校验。

## 0. 前置与目录约定

按 [README.md](README.md) 的“统一数据准备”和“自定义 shard 计划”生成 `$RAW/dat`、`$PLAN1`、`$PLAN2`。

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export OUT="$ASTRO_DATA/webui"
export BIN="$ASTRO_DATA/bin"
export PLAN1="$ASTRO_DATA/plan-1177938016.tsv"
export PLAN2="$ASTRO_DATA/plan-1371581520.tsv"

mkdir -p "$BIN" "$OUT"/{db,jobs,shard/ds1,shard/ds2,arcset,meta}
```

plan 文件必须对 WebUI 进程可见，使用绝对路径。两个 job 的 **Source root** 分别指向各自的 dataset 目录，不能都填 `$RAW/dat` 父目录。

## 1. PostgreSQL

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

## 2. 构建并启动 WebUI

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

## 3. dataset 1 + arcset：New Pipeline

进入 **Datasets**，点击 **New Pipeline**，按下表填写：

| 字段 | 值 |
|---|---|
| Job type | `full pipeline (dataset + arcset)` |
| Source root | `$RAW/dat/1177938016` 的绝对路径 |
| Plan file | `$PLAN1` |
| Dataset name | `1177938016` |
| Shard root | `$OUT/shard/ds1` |
| Format | `tar` |
| Compress | `zstd` |
| Shard max bytes (dataset/arcset) | `10485760` |
| Verify checksum | `yes` |
| Export arcset.json | `no` |
| Arcset name | `astro-webui-two`（可加时间戳） |
| Arcset target root | `$OUT/arcset` |
| Arcset EC | `5+2` |
| Arcset groups | `1` |
| Arcset layout | `raid3` |
| Partition capacity | `10GB` |

点击 **Start**，等待 Job 状态变为 `succeeded`。

此时 dataset 1 单独完成：48 个 DATA、10 个 stripe、20 个 EC、2 个 PAD；`arcset.complete` 已执行，Arcsets 状态为 `completed`。边界 stripe 是 `stripe_seq=9`，包含 3 个 DATA 和 2 个 PAD。

取得 job 结果（下面的 `latest_job` 取最近一次成功的同类 job）：

```sh
latest_job() {
  curl -sS http://127.0.0.1:8080/api/jobs | python3 -c '
import json, sys
want = sys.argv[1]
for job in json.load(sys.stdin)["data"]:
    if job["type"] == want and job["status"] == "succeeded":
        print(job["id"])
        break
' "$1"
}

JOB1=$(latest_job full_pipeline)
JOB1_JSON=$(curl -sS "http://127.0.0.1:8080/api/jobs/$JOB1")

export AS_ID=$(printf '%s' "$JOB1_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["arcset_id"])')
export DS1_UID=$(printf '%s' "$JOB1_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["dataset_uid"])')

echo "arcset_id=$AS_ID dataset1=$DS1_UID"

curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID/stripes" | python3 -c '
import json,sys
for st in json.load(sys.stdin)["data"]["stripes"]:
    if st["stripe_seq"] == 9:
        print(st)
'
# data_count=3 pad_count=2 ec_count=2 state=ec_ready
```

## 4. dataset 2：New Pipeline，job type 选 dataset only

再次点击 **New Pipeline**，按下表填写：

| 字段 | 值 |
|---|---|
| Job type | `dataset only` |
| Source root | `$RAW/dat/1371581520` 的绝对路径 |
| Plan file | `$PLAN2` |
| Dataset name | `1371581520` |
| Shard root | `$OUT/shard/ds2` |
| Format | `tar` |
| Compress | `zstd` |
| Shard max bytes | `10485760` |
| Verify checksum | `yes` |

Arcset 字段留空。点击 **Start**，等待 `succeeded`。

dataset 2 完成 48 个 DATA shard；此时还没有加入 arcset。

```sh
JOB2=$(latest_job dataset_pipeline)
JOB2_JSON=$(curl -sS "http://127.0.0.1:8080/api/jobs/$JOB2")

export DS2_UID=$(printf '%s' "$JOB2_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["dataset_uid"])')
export DS2_COUNT=$(printf '%s' "$JOB2_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["data"]["result"]["shard_count"])')

echo "dataset2=$DS2_UID shards=$DS2_COUNT"
# shards=48
```

## 5. 在 Arcset 页面追加 dataset 2

进入 **Arcsets**，找到 dataset 1 创建的 arcset，点击 **View**。

- 在 **Overview** 点击 **Append dataset**。
- 选择 `1371581520 (built)`，点击 **Append**。
- Append 成功后会显示 `dataset_key`；在 **Datasets** 标签页中可以看到 `append_order=1`，arcset 状态回到 `building`。

等价的 API 调用：

```sh
curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/append" \
  -H 'Content-Type: application/json' \
  -d "{\"dataset_uid\":\"$DS2_UID\"}"
```

## 6. 逐 shard 导入 dataset 2 的 DATA

WebUI 的 **Import DATA shard** 一次只提交一个 `dataset_seq`。48 个 shard 用 API 循环：

```sh
for seq in $(seq 0 $((DS2_COUNT - 1))); do
  curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/import-data-shard" \
    -H 'Content-Type: application/json' \
    -d "{\"dataset_uid\":\"$DS2_UID\",\"dataset_seq\":$seq}" >/dev/null
done
```

导入完成后，`stripe_seq=9` 的 2 个 PAD 被 dataset 2 的前两个 shard 替换，该 stripe 的 EC 被删除并标记 `stale`。此时是中间状态：

```sh
curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID" | python3 -c '
import json,sys
d = json.load(sys.stdin)["data"]
print("data=%d ec=%d pad=%d status=%s" % (
    d["data_shards"], d["ec_shards"], d["pad_shards"], d["status"]))
'
# data=96 ec=18 pad=0 status=building

确认边界 stripe 的 PAD 已被替换：

```sh
curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID/stripes" | python3 -c '
import json,sys
for st in json.load(sys.stdin)["data"]["stripes"]:
    if st["stripe_seq"] == 9:
        print(st)
'
# data_count=5 pad_count=0 ec_count=0 state=stale
```

最终需要重新生成 PAD/EC：`stripe_seq=9` 重新编码，`stripe_seq=10..19` 新增编码，`stripe_seq=19` 还需要 4 个 PAD。

## 7. CLI 生成 PAD/EC，WebUI API 导入

数据面编码由同版本 CLI 执行；元数据仍由 WebUI API 导入。

```sh
while read -r g s; do
  PAD_DIR="$OUT/meta/pad-$g-$s"
  "$BIN/packfs" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$PAD_DIR"
  curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/import-parity" \
    -H 'Content-Type: application/json' \
    -d "{\"metadata_dir\":\"$PAD_DIR\"}" >/dev/null

  EC_DIR="$OUT/meta/ec-$g-$s"
  "$BIN/packfs" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$EC_DIR"
  curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/import-parity" \
    -H 'Content-Type: application/json' \
    -d "{\"metadata_dir\":\"$EC_DIR\"}" >/dev/null
done < <(curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID/stripes" | python3 -c '
import json,sys
for st in json.load(sys.stdin)["data"]["stripes"]:
    print(st["group_no"], st["stripe_seq"])
')
```

执行后，Overview 应显示 `DATA 96 / EC 40 / PAD 4`。再确认边界 stripe 和最后一个 stripe：

```sh
curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID/stripes" | python3 -c '
import json,sys
for st in json.load(sys.stdin)["data"]["stripes"]:
    if st["stripe_seq"] in (9, 19):
        print(st)
'
# stripe_seq=9:  data_count=5 pad_count=0 ec_count=2 state=ec_ready
# stripe_seq=19: data_count=1 pad_count=4 ec_count=2 state=ec_ready
```

## 8. 逐 stripe 校验

```sh
while read -r g s; do
  curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/validate" \
    -H 'Content-Type: application/json' \
    -d "{\"group\":$g,\"stripe_seq\":$s}" |
    python3 -c '
import json,sys
d = json.load(sys.stdin)["data"]
print("group=%s stripe=%s failed=%s" % (sys.argv[1], sys.argv[2], d["failed"]))
' "$g" "$s"
done < <(curl -sS "http://127.0.0.1:8080/api/arcsets/$AS_ID/stripes" | python3 -c '
import json,sys
for st in json.load(sys.stdin)["data"]["stripes"]:
    print(st["group_no"], st["stripe_seq"])
')
```

每个 stripe 都应输出 `failed=0`。也可以只在 UI 的 **Validate** 表单中逐个 stripe 执行。

## 9. 完成并导出

UI：在 **Overview** 点击 **Complete**，通过后点击 **Export**；导出目录填 `$OUT/arcset`。

等价的 API：

```sh
curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/complete" \
  -H 'Content-Type: application/json' -d '{}'

curl -sS -X POST "http://127.0.0.1:8080/api/arcsets/$AS_ID/export" \
  -H 'Content-Type: application/json' \
  -d "{\"target_root\":\"$OUT/arcset\"}"
```

## 10. 预期结果

页面最终状态：

- Datasets：两个 dataset 均为 `built`，各 48 个 shard。
- Arcsets：arcset 为 `completed`；Datasets 标签页为 `append_order=0`（`1177938016`）和 `1`（`1371581520`）。
- Overview：`DATA 96 / EC 40 / PAD 4`。
- Stripes：20 个 stripe 全部 `ec_ready`；`stripe_seq=9` 为 5 DATA + 2 EC（原来的 2 个 PAD 已被 dataset 2 替换），`stripe_seq=19` 为 1 DATA + 4 PAD + 2 EC。
- `$OUT/arcset/arcset.json` 存在。

## 11. 清理

停止 WebUI 进程后：

```sh
docker rm -f packfs-pg-astro-webui >/dev/null 2>&1 || true
rm -rf "$OUT"
# $RAW 和两份 plan 保留
```

## 常见问题

| 现象 | 原因 | 处理 |
|---|---|---|
| `plan file references unknown file` | plan 的 `file_path` 与扫描结果不一致 | 按 README 为对应 dataset 重新生成 plan |
| `plan does not cover file` | 有源文件未出现在 plan 中 | 修正 planner，确保覆盖全部文件 |
| `open plan file: no such file` | Plan file 路径不是绝对路径或 WebUI 不可见 | 使用绝对路径并确认权限 |
| arcset API 返回 503 | `PACKFS_PG_URL` 未设置或连接失败 | 设置正确 DSN，确认 PostgreSQL 可连 |
| `relation "t_arcset" does not exist` | 新库未导入 schema，或旧库未迁移 | 导入 `build/postgres/arcset_schema.sql`，旧库执行 `packfs db migrate` |
| `JOB_BUSY` | 已有 job 在运行 | 等当前 job 结束或取消 |
| Append 后仍显示 completed | 页面未刷新 | 刷新 Arcset 详情；append 成功会回到 `building` |
| 追加后 EC 数量变少或 stripe 显示 stale | PAD 被 DATA 替换，旧 EC 失效 | 按第 7 节重新生成 PAD/EC 并导入 |
| Complete 失败 | 仍有 stripe 未 `ec_ready` | 检查 Stripe 列表，重新执行 `stripe pad/ec` 和 `import-parity` |
