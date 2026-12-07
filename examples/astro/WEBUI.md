# 通过 WebUI 运行 astro 全流程

本文用 `examples/astro` 的仿真数据，在 WebUI 中启动一个 `full_pipeline` job，完成：

```text
dataset 计划 -> shard pack/import -> mark-built -> dataset verify
-> arcset create/append/import-data
-> PAD/EC -> stripe validate -> arcset complete -> arcset export
```

> WebUI 的 `full_pipeline` 当前不包含 `stripe recover`、恢复后的 EC 重建、`shard unpack` 和 FUSE 挂载；这些仍按 [MANUAL.md](MANUAL.md) 使用 CLI。WebUI 的 Arcset 详情页可以导入 `import-recovered` / `import-parity` 的结果。

## 1. 前置条件

- 已构建同版本的 `packfs` 和 `packfs-webui`。
- PostgreSQL 可用；新库需要导入 `build/postgres/arcset_schema.sql`。
- WebUI 进程能读写本文使用的绝对路径。
- 数据面步骤由 WebUI 调用 `--packfs-bin` 指定的 CLI 执行。

### 1.1 PostgreSQL

如果已有可用的 `PACKFS_PG_URL`，跳过本节。下面用临时数据库演示：

```sh
PG_DB=packfs_webui_astro

docker exec packfs-pg psql -U packfs -d postgres \
  -c "DROP DATABASE IF EXISTS $PG_DB" \
  -c "CREATE DATABASE $PG_DB"

docker exec -i packfs-pg psql -U packfs -d "$PG_DB" \
  < build/postgres/arcset_schema.sql

export PACKFS_PG_URL="postgres://packfs:changeme@127.0.0.1:5432/$PG_DB?sslmode=disable"
```

已有数据库不要重复导入 schema；只设置 `PACKFS_PG_URL`。

### 1.2 构建二进制

在仓库根目录执行：

```sh
go build -o /tmp/packfs ./cmd/cli
go build -o /tmp/packfs-webui ./cmd/webui
```

已有数据库升级：

```sh
PACKFS_PG_URL="$PACKFS_PG_URL" /tmp/packfs db migrate
```

### 1.3 生成 astro 仿真数据

```sh
ROOT=/tmp/packfs-webui-astro
rm -rf "$ROOT"
mkdir -p "$ROOT"/{db,jobs,shard,arcset,data}

cd /path/to/packfs
DATA_ROOT="$ROOT/data" bash examples/astro/simulate.sh examples/astro/dataset.def

find "$ROOT/data/dat/1177938016" -type f | wc -l
# 1920
```

### 1.4 启动 WebUI

```sh
PACKFS_PG_URL="$PACKFS_PG_URL" /tmp/packfs-webui \
  --addr=127.0.0.1:8080 \
  --db-dir="$ROOT/db" \
  --job-dir="$ROOT/jobs" \
  --packfs-bin=/tmp/packfs
```

浏览器打开 `http://127.0.0.1:8080`。

> WebUI 默认只监听 `127.0.0.1`，没有认证。需要共享访问时由反向代理加认证，不要直接暴露到公网。

## 2. 在页面启动全流程

进入 **Datasets** 页，点击 **New Pipeline**。

不要点 **New Dataset**；`New Dataset` 只写计划，不打包、不建 arcset。只跑 dataset 时，Job type 选 `dataset only`，不需要 PostgreSQL。

按下表填写：

| 字段 | 值 | 说明 |
|---|---|---|
| Job type | `full pipeline (dataset + arcset)` | 完整流程 |
| Source root | `/tmp/packfs-webui-astro/data/dat` | 必须绝对路径；扫描其下的 `1177938016/` |
| Dataset name | `1177938016` | 与 `dataset.def` 一致 |
| Shard root | `/tmp/packfs-webui-astro/shard` | DATA shard 输出目录 |
| Format | `tar` | astro 示例配置 |
| Compress | `zstd` | astro 示例配置 |
| Shard max bytes | `10485760` | 10MiB；配合 `group_size=40` 得到 48 个 shard |
| Group regex | `ch([0-9]+)` | 按 channel 分组 |
| Group index | `1` | 取 `ch` 后的数字 |
| Group size | `40` | 每个 channel 40 个文件 |
| Verify checksum | `yes` | 对 DATA shard 做 SHA-256 校验 |
| Export arcset.json | `yes` | 结束后生成清单 |
| Arcset name | `astro-webui` | 可加时间戳避免重名 |
| Arcset target root | `/tmp/packfs-webui-astro/arcset` | EC/PAD 与 `arcset.json` 输出目录 |
| Arcset EC | `4+2` | 48 个 DATA shard 组成 12 个 stripe |
| Arcset groups | `1` | 单 group |
| Arcset layout | `raid3` | 与 CLI 示例一致 |
| Partition capacity | `10GB` | 每个 partition 容量 |
| Arcset shard max bytes | `10485760` | 与 dataset 侧一致 |

点击 **Start**。页面会打开 job 抽屉，显示步骤时间线、日志、取消按钮，以及 dataset/arcset 跳转。

## 3. 预期结果

Job 状态从 `running` 变为 `succeeded`，结果中 `status=completed`，并包含 `dataset_uid`、`sqlite_path`、`arcset_id`、`dataset_key`。

关键产物：

```text
$ROOT/db/<dataset_uid>.db
$ROOT/shard/0000.tar ... 0047.tar
$ROOT/arcset/<partition>/...
$ROOT/arcset/arcset.json
```

预期计数：

| 项目 | 数量 |
|---|---:|
| 原始文件 | 1920 |
| DATA shard | 48 |
| stripe | 12 |
| EC shard | 24 |
| 总 shard | 72 |

Job 步骤顺序：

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

`m=0` 时会跳过 `stripe.pad`、`arcset.import_pad`、`stripe.ec`、`arcset.import_ec`。

## 4. 在 WebUI 中验收

- **Datasets** 页：能看到 `1177938016`，状态 `built`，shard 数 48。
- **Arcsets** 页：能看到 `astro-webui`，状态 `completed`，health 为 `ok`，`ParityDegraded=false`。
- Arcset 详情：
  - **Datasets**：包含该 dataset，`dataset_key` 形如 `ds<8位>`。
  - **Shards**：DATA 48、EC 24、PAD 0，总数 72。
  - **EC Layout**：12 个 stripe，每个 stripe 为 `ec_ready`。
- 导出 manifest：`$ROOT/arcset/arcset.json` 存在。

如需用 CLI 复核：

```sh
PACKFS_PG_URL="$PACKFS_PG_URL" /tmp/packfs arcset show --id=<arcset_id>
PACKFS_PG_URL="$PACKFS_PG_URL" /tmp/packfs stripe list --arcset-id=<arcset_id> --json
```

## 5. 用 API 启动同一流程

浏览器方式等价于调用 `POST /api/jobs`。适合脚本化或排查。

```sh
cat > /tmp/packfs-webui-astro/job.json <<'JSON'
{
  "type": "full_pipeline",
  "root_dir": "/tmp/packfs-webui-astro/data/dat",
  "name": "1177938016",
  "shard_root": "/tmp/packfs-webui-astro/shard",
  "format": "tar",
  "compress": "zstd",
  "shard_max_bytes": 10485760,
  "group_regex": "ch([0-9]+)",
  "group_index": 1,
  "group_size": 40,
  "verify_checksum": true,
  "export": true,
  "arcset": {
    "name": "astro-webui",
    "target_root": "/tmp/packfs-webui-astro/arcset",
    "ec": "4+2",
    "groups": 1,
    "layout": "raid3",
    "partition_width": 2,
    "seq_width": 3,
    "partition_capacity": "10GB",
    "shard_max_bytes": 10485760
  }
}
JSON

curl -sS -X POST http://127.0.0.1:8080/api/jobs \
  -H 'Content-Type: application/json' \
  --data-binary @/tmp/packfs-webui-astro/job.json
```

返回 `data.job_id` 后查询：

```sh
JOB_ID=<job_id>

curl -sS "http://127.0.0.1:8080/api/jobs/$JOB_ID"
curl -sS "http://127.0.0.1:8080/api/jobs/$JOB_ID/logs?offset=0"
```

`GET /api/jobs/{id}` 的 `data.status` 为 `running` / `succeeded` / `failed`；`data.result.status` 在 arcset 流程完成后为 `completed`。

## 6. 当前限制

- **不包含恢复**：WebUI `full_pipeline` 没有 `stripe recover`。需要恢复时，按 [MANUAL.md](MANUAL.md) 的恢复章节执行 CLI；恢复后的 `import-recovered` / `import-parity` 可在 WebUI Arcset 详情页操作。
- **不包含 unpack/FUSE**：解包和挂载仍用 CLI。
- **WebUI 建流程仍写扁平布局**：`--db-dir` 下生成 `<dataset_uid>.db`；CLI 的固定目录 `$STORE_ROOT/datasets/<dataset_key>/dataset.db` 已能被 WebUI 发现，但 WebUI 的 `New Pipeline` 还没有切到固定目录。
- **单机串行 job**：同一时间只运行一个 job；并发提交返回 `JOB_BUSY`。
- **job 不持久化**：WebUI 重启后内存中的 job 记录丢失；`--job-dir` 下的目录和日志保留，需手工清理。
- **路径可见性**：WebUI 进程和 `--packfs-bin` 必须看到同一组绝对路径；容器部署时挂载路径必须一致。

## 7. 常见问题

| 现象 | 原因 | 处理 |
|---|---|---|
| `arcset API` 返回 503 / `PostgreSQL unavailable` | `PACKFS_PG_URL` 未设置或连接失败 | 设置正确 DSN，确认 PG 可连 |
| `relation "t_arcset" does not exist` | 新库没有导入 schema，或旧库未迁移 | 新库导入 `build/postgres/arcset_schema.sql`；已有库执行 `packfs db migrate` |
| `full_pipeline requires PostgreSQL` | 启动 WebUI 时没有 PG | 重启 WebUI 并设置 `PACKFS_PG_URL` |
| job 在 `dataset.pack` 失败 | `--packfs-bin` 不可执行、路径不可写或磁盘不足 | 检查二进制、权限、空间 |
| `root_dir must be an absolute path` | 表单填了相对路径 | 改成绝对路径 |
| `JOB_BUSY` | 已有 job 在运行 | 等当前 job 结束或取消 |
| job 成功但没有 `arcset.json` | 没有勾选 `Export arcset.json` | 重新运行或单独执行 `arcset export` |
| WebUI 列表看不到 dataset | `--db-dir` 指错目录 | 指向包含 `<uid>.db` 或 `<dataset_key>/dataset.db` 的目录 |

## 8. 清理

仅清理本文的临时数据：

```sh
rm -rf /tmp/packfs-webui-astro
```

如果使用临时 PostgreSQL 数据库：

```sh
docker exec packfs-pg psql -U packfs -d postgres \
  -c 'DROP DATABASE IF EXISTS packfs_webui_astro'
```
