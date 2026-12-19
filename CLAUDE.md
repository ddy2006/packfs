# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

> **2026-12 设计**：CLI 按数据面/元数据面拆分，`--dataset-db` 缺省 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时 `dataset create` 使用固定目录。旧命令已移除。目标命令与流程见 `docs/design/commands-db.md` 和 `docs/design/shard-location.md`。`examples/astro` 已迁移；WebUI 已切换到新 API；旧 API、`makeec`、`recoverec.Run` 已删除。

## 构建与测试

```sh
go build ./...                       # 全量编译
go build -o packfs ./cmd/cli         # 编译 CLI 二进制
go build -o packfs-webui ./cmd/webui # 编译 WebUI 二进制
go test ./...                   # 全部测试
go test -v ./internal/dataset/  # 单包测试
PACKFS_TEST_PG_URL=postgres://... go test ./internal/...  # 含 PG 集成测试
```

PG 集成测试使用临时 schema（`internal/pgtest`），未设置 `PACKFS_TEST_PG_URL` 时自动跳过；不会污染 public schema。

根目录没有 Makefile；`build/postgres/Makefile`、`build/webui/Makefile` 仅用于构建 Docker 镜像。

## WebUI

WebUI 是独立二进制 `packfs-webui`，不再是 `packfs` CLI 的子命令。

```sh
go build -o packfs-webui ./cmd/webui
PACKFS_PG_URL='postgres://...' ./packfs-webui --addr=127.0.0.1:8080 --db-dir=/data/packfs/datasets
# 浏览器打开 http://localhost:8080
```

- 入口在 `cmd/webui/main.go`；REST handler 在 `cmd/webui/handler/`；路由在 `cmd/webui/router/`。
- 前端在 `cmd/webui/frontend/`，通过 `cmd/webui/embed.go` 的 `//go:embed all:frontend` 嵌入。
- dataset 端点读 `--db-dir` 下的 SQLite，arcset 端点读 PG；`--db-dir` 缺省 `$PACKFS_DATASET_DB_DIR` 或 `~/data/packfs/datasets`。
- PostgreSQL 通过 `PACKFS_PG_URL` 配置；未配置时 dataset 功能可用，arcset 端点返回 503。
- 容器部署见 `build/webui/` 与 `build/compose.yaml`；容器内外必须用相同绝对路径挂载 dataset/shard 目录。
- 工作流管道末端为“移交下游存储”，不展示介质/磁带状态。

## 项目概述

packfs 是一个文件打包系统，将目录中的小文件合并成大文件（shard），减少磁盘碎片。支持 EC 纠删码（Reed-Solomon），允许丢失 ≤m 个 shard 仍可恢复。

```
dataset SQLite ──dataset_uid──> PG t_dataset_ref ──r_arcset_dataset_ref──> arcset
       └── DATA shard ──> segment ──> file
```

- **dataset**：不可变文件集合；每个 dataset 一个 SQLite，持有 file/segment/DATA shard 与存储配置（format/compress/shard_max_bytes）
- **arcset**：EC 纠删码容器，元数据在全局 PostgreSQL；多个 dataset 通过 append 关联
- **shard**：打包大文件，由多个 segment 组成，含 BLAKE3 checksum。dataset 层只有 DATA；arcset 层有 DATA / EC / PAD
- **segment**：shard 内一个片段，对应源文件的某个字节范围

## 目录结构

| 目录 | 用途 | 详见 |
|------|------|------|
| `internal/` | 领域模型 + Store + 业务逻辑 | `internal/CLAUDE.md` |
| `cmd/cli/` | CLI 适配层 + cobra 命令 | `cmd/cli/README.md`、`cmd/cli/CLAUDE.md` |
| `cmd/webui/` | 独立 WebUI 二进制、REST handler、前端资源 | `cmd/webui/README.md` |
| `docs/` | 文档入口、系统设计、数据面 I/O | `docs/README.md`、`docs/design/`、`docs/data-plane/` |
| `internal/fuse/` | 只读 FUSE 文件系统（hanwen/go-fuse/v2） | 本文件 |
| `internal/simulate/` | 仿真数据生成（crypto/rand） | 本文件 |
| `cmd/cli/fs/` | `packfs fs mount` 命令 | 本文件 |
| `build/` | SQL schema（pg/sqlite）、Docker | — |

## 数据库

核心链路使用两层存储，见 `docs/design/storage-architecture.md`：

- 每个 dataset 一个 SQLite：`--dataset-db`，缺省当前目录 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时 `dataset create` 使用 `$STORE_ROOT/datasets/<dataset_key>/dataset.db`；保存 `t_dataset` / `t_file` / `t_shard`(DATA) / `t_shard_replica`(构建期副本，`dataset mark-built` 清空) / `t_segment`；应用可附加自定义表（packfs 不删除），可检索摘要放 `t_dataset.metadata` 随快照同步。
- 全局元数据使用 PostgreSQL：`PACKFS_PG_URL`；保存全局 dataset 摘要 `t_dataset_ref`（含 `status`/`format`/`compress`/`shard_max_bytes`/`num_files`/`total_bytes`/`shard_count`/`shard_bytes`/`build_completed_at`/`last_access_at`/metadata 快照）、dataset 级 shard 摘要 `t_dataset_shard_summary`、`t_arcset` / `r_arcset_dataset_ref` / `t_stripe` / `t_shard`(DATA/EC/PAD) / `t_shard_replica`（临时/额外副本，`arcset complete` 清空）。副本类型为 `global`/`node`/`object`（移除 `offline`）；dataset/arcset 可用 `--shard-object-root`/`--object-root` 配置对象存储规范根（全局文件优先）。`t_fs_mount` 已废弃。
- 配置 PG 时，`dataset create` / `import-shard` / `mark-built` 自动登记/更新摘要；`arcset append` / `import-data-shard` 复用并补登记；历史 dataset 用 `dataset register` / `dataset sync` 补登记；`dataset touch-access` 及 unpack/copy/FUSE 读取更新 `last_access_at`。
- 旧 `SQLITE_DB` / `~/data/packfs.db` 路径已删除；新代码不要依赖它。
- 大部分业务字段在 JSON `metadata` 列中，表结构只保留 id、关联键和核心状态。

`dataset create` 用 `BatchAddFileRecords`（多值 INSERT，199 行/批），10 万文件 ~11s。`PACKFS_BATCH_INSERT` 可调批大小。

## 状态机

```
dataset SQLite:  building ──shard pack/import──> built + frozen
                    ▲
                    └── arcset append 不冻结
arcset:          building ──> completed
                    ▲             │
                    └── append ───┘
```

- `building` / `built`：dataset SQLite 状态；`dataset create` 只写计划，全部 shard packed 后 `dataset mark-built` 置 `built` 并冻结。
- `frozen`：`dataset mark-built` 后只读；`arcset append` 不冻结。
- 不记录 relation 的 registered/absorbed 状态；arcset DATA shard 行表示已导入。
- `building` / `completed`：arcset 状态；`build_phase` / `parity_degraded` 查询时由 stripe 派生，`health` 由外部全量校验维护。详见 `docs/design/arcset-lifecycle.md`。
- 介质写入状态属于下游存储系统，packfs 不记录。

## EC 纠删码

当前实现：`stripe ec` / `stripe pad` 生成 EC/PAD 文件，`arcset import-parity` 写元数据；一次一个 stripe。参数约束：k 1..24；m 为 0 或 `{2,4,6}`；`k+m ≤ 24`。`m=0` 表示不启用 EC。

> 数据面命令为 `stripe pad/ec/validate/recover`，控制面为 `arcset import-data-shard/import-parity/import-recovered`；对象模型见 `docs/design/objects.md`。

100GB 级 shard 使用 `internal/ec/stream.go` 的分块流式编码/恢复/校验；旧 `internal/ec` 非流式 API 仅供测试兼容。

```sh
# 创建 arcset 时指定 EC 参数（--ec=8 表示无 EC）
packfs arcset create --name=my-arc --target-root=/data/arc --ec=8+4 --shard-max-bytes=1073741824

# dataset 计划/打包/导入
packfs dataset create --root-dir=/data/source --shard-max-bytes=1073741824
packfs shard pack --dataset-seq=0 --metadata-out=/work/meta/0
packfs dataset import-shard --metadata-dir=/work/meta/0
packfs dataset mark-built
packfs dataset register --dataset-db=/data/datasets/<dataset_key>/dataset.db
packfs dataset sync --dataset-dir=/data/datasets
packfs dataset touch-access --dataset-db=/data/datasets/<dataset_key>/dataset.db
packfs arcset append --id=1
packfs arcset import-data-shard --id=1 --dataset-uid=<uid> --dataset-seq=0

# EC/PAD（数据面 + 元数据面；按 stripe 循环）
packfs stripe pad --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/work/pad
packfs arcset import-parity --id=1 --metadata-dir=/work/pad
packfs stripe ec --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/work/ec
packfs arcset import-parity --id=1 --metadata-dir=/work/ec

# 查看条带；恢复该 stripe 的全部坏 DATA
packfs stripe list --arcset-id=1 --json
packfs stripe show --arcset-id=1 --group=0 --stripe-seq=0
packfs stripe recover --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/work/recover
packfs arcset import-recovered --id=1 --metadata-dir=/work/recover
```

EC 后的文件命名：`<partition>/<seq>D-<dataset_key>-<原名>`（数据）/ `<partition>/<seq>E.<ext>`（校验）/ `<partition>/<seq>P.<ext>`（PAD）。

## dataset build 完成

1. `dataset create` 写计划；配置 PG 时登记 dataset 摘要与 planned shard 摘要；`shard pack` + `dataset import-shard` 逐个 packed 并更新 shard 摘要。
2. `dataset mark-built` 校验所有 DATA shard checksum 和数量，写入 `build_completed_at` 并同步最终摘要。
3. 置 `t_dataset.status=built`，冻结 dataset SQLite；`arcset append` 不冻结。
4. 不再使用 `dataset finalize`，不复制全局 `packfs.db`。历史 dataset 可用 `dataset register` / `dataset sync` 补登记。

## Shard 分组逻辑

1. 按 **dataset 为粒度** 分组文件（一个 shard 不跨 dataset）。
2. 组内文件按顺序累加，超过 `shard_max_bytes` 时关闭当前 shard，新建下一个。
3. 单个文件超过 `shard_max_bytes` 时拆分多段，不超时文件保持完整。
4. shard 序号从 0 开始，4 位整数命名（如 `0000.tar`）。格式由 dataset metadata 控制。

EC 后的 shard 文件命名（目标）：
- Data: `<partition>/<seq>D-<dataset_key>-<原名>`（如 `00/000D-ds3f2a1c9b-0000.tar`）
- EC:   `<partition>/<seq>E.<ext>`（如 `08/000E.tar`）
- PAD:  `<partition>/<seq>P.<ext>`（如 `05/000P.tar`）

## FUSE 挂载

```sh
# dataset：从含 *.db 的目录自动发现；不依赖 PG，不写挂载记录
packfs fs mount --source-root=/data/datasets --mount-point=/mnt/pk
packfs fs mount --dataset-db=/data/datasets/<uid>.db --mount-point=/mnt/pk

# arcset：PG 必需；可用 --dataset-db-dir 覆盖 dataset SQLite 路径
packfs fs mount --arcset-id=1 --dataset-db-dir=/data/datasets --mount-point=/mnt/pk

packfs fs list
packfs fs umount --mount-point=/mnt/pk
packfs fs fsck --dataset-db=/data/datasets/<uid>.db [--checksum]
packfs fs fsck --arcset-id=1 [--dataset-db-dir=...] [--checksum] [--ec]
```

- 基于 `hanwen/go-fuse/v2`，只读；bin 随机读最优。
- dataset 挂载按统一 `location` 定位：构建期 SQLite 副本优先；定稿后规范路径回退（全局文件优先，对象存储其次），已注册 arcset 时回退 arcset 布局/PG 临时副本。全量 `shard unpack` 也使用解析路径。
- arcset 挂载读 PG + 各 dataset SQLite；根目录为 `<dataset_key>/`。
- 无压缩直接 seek+read；segment 级压缩按需解压；shard 级压缩全量解压（慢）。
- 物理 shard 缺失时 `Open` 返回 `ENOENT`。
- 挂载不写数据库；`fs list` / `fs umount` 以本机 OS 挂载表为准。
- fsck 报告 `files`：dataset 为本 dataset 文件数；arcset 为所有关联 dataset 文件数之和。
- ISO 现有代码保留，但不支持 FUSE 挂载；bin 支持跨 shard 大文件，tar/iso 不拆分。

## 分组计划

不再使用旧 shard 分组 `.def` 文件；`examples/astro/dataset-1.def`、`dataset-2.def` 仅为仿真/脚本配置。`dataset create` 扫描源目录，写 `t_file` + `t_shard(state=planned)` + `t_segment`；`shard pack --dataset-seq=N` 读计划生成单个 shard。

- 自定义分组通过 `dataset create` 参数或一次性导入结果实现；最终落在三张表。
- `dataset import-shard` 写 packed 状态和构建期 `t_shard_replica`；`dataset mark-built` 校验后清空 SQLite 副本并冻结 SQLite。
- 压缩模式和打包格式从 dataset metadata 读取；`shard pack` 不再读 `.def`。
