# 构建与容器

## 数据库 schema

新设计采用两层数据库：

| 文件 | 数据库 | 用途 |
|------|--------|------|
| `sqlite/dataset_schema.sql` | 每个 dataset 一个 SQLite | `t_dataset` / `t_file` / `t_shard`(DATA) / `t_shard_replica` / `t_segment`；计划与构建结果 |
| `postgres/arcset_schema.sql` | 全局 PostgreSQL v1 baseline | `t_dataset_ref` / `t_arcset` / `r_arcset_dataset_ref` / `t_shard`(DATA/EC/PAD) / `t_shard_replica`；后续迁移由 `packfs db migrate` 应用 |

- dataset SQLite 在 `dataset mark-built` 后冻结；`arcset append` 不冻结。
- PostgreSQL 不保存 file/segment 明细；DATA shard 的 `file_size` / `checksum` 是快照。
- `t_fs_mount` 已废弃，仅为兼容旧库保留 DDL；新挂载不写该表。
- `t_shard.logical_path` 是规范相对路径；`t_shard_replica` 记录物理副本。
- 无跨库外键；逻辑键为 `dataset_uid` + `dataset_seq`。
- `postgres/Dockerfile` 直接初始化 `postgres/arcset_schema.sql`。

## compose

`compose.yaml` 构建并启动 PostgreSQL 与 WebUI：

```sh
docker compose -f build/compose.yaml up -d --build
docker compose -f build/compose.yaml ps

export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable'
curl http://127.0.0.1:8080/api/health
```

服务：

| 服务 | 容器 | 说明 |
|------|------|------|
| `postgres` | `packfs-pg` | 初始化 `postgres/arcset_schema.sql` |
| `webui` | `packfs-webui` | `packfs-webui` + `packfs` CLI；连接 `postgres` |

- WebUI 默认只绑定宿主机 `127.0.0.1:8080`，不直接暴露到外网；需要远程访问时自行加反向代理和认证。
- WebUI 镜像使用 CGO（`mattn/go-sqlite3`），运行阶段为 Debian slim，不使用 scratch/alpine。
- WebUI 镜像内置 `packfs` CLI，用于 `New Pipeline` 的 `shard pack/verify/pad/ec` 和 `arcset export`；CLI 与 WebUI 来自同一构建上下文。
- 数据卷为 `build_packfs-pgdata`；首次启动时执行 v1 baseline `arcset_schema.sql`。已发布版本的已有库升级使用 `packfs db migrate`：

```sh
docker compose -f build/compose.yaml exec webui packfs db migrate
```

**2026-12 checksum 变更**：当前尚未生产发布，v1 baseline 已直接改为 `checksum`；2026-12-12 之前创建的开发/基准库必须重建。生产发布后，schema 变更只新增迁移文件。

只有明确要丢弃现有数据时，才重建卷：

```sh
docker compose -f build/compose.yaml down -v
docker compose -f build/compose.yaml up -d --build
```

## WebUI 数据目录

compose 默认把宿主 `${PACKFS_STORE_ROOT:-/data/packfs}` 以相同绝对路径挂入容器。dataset 元数据中的 `shard_root` 是绝对路径，容器内外必须一致；否则 `mark-built`、`validate`、`fsck` 找不到 shard。

```sh
# 宿主数据在 /srv/packfs/datasets、/srv/packfs/arcsets 时
# PACKFS_STORE_ROOT 必须是绝对路径
PACKFS_STORE_ROOT=/srv/packfs docker compose -f build/compose.yaml up -d --build
```

容器内默认：

- `PACKFS_DATASET_DB_DIR=${PACKFS_STORE_ROOT}/datasets`
- `PACKFS_WEBUI_JOB_DIR=${PACKFS_STORE_ROOT}/jobs`
- `PACKFS_BIN=/usr/local/bin/packfs`
- `PACKFS_WEBUI_ADDR=:8080`
- `PACKFS_PG_URL=postgres://packfs:${POSTGRES_PASSWORD:-changeme}@postgres:5432/packfs?sslmode=disable`

WebUI 的 `New Pipeline` 会在 `PACKFS_WEBUI_JOB_DIR` 下创建每个 job 的 metadata 目录，并调用内置 `packfs` 执行数据面步骤。该目录必须位于已挂载的同一绝对路径下；compose 已将它放在 `${PACKFS_STORE_ROOT}/jobs`。

Filesystem 页签只显示容器挂载命名空间中的 packfs 挂载；宿主 FUSE 挂载需在宿主机用 `packfs fs list` 查看。

## 单独构建 WebUI 镜像

```sh
cd build/webui
make build                 # packfs/webui:latest
make push                  # docker push
make clean
```

## 单独构建 PostgreSQL 镜像

```sh
cd build/postgres
make build                 # hub.cstcloud.cn/packfs/database
make push
make clean
```

## 单独构建 CLI 镜像

`build/cli` 把 `packfs` CLI 编进镜像，并在镜像内提供数据面/元数据面脚本；脚本通过结果目录（默认 `$PACKFS_WORK_ROOT/results`）下的文件传递数据面产物。

```sh
cd build/cli
make build                 # packfs/cli:latest 与 packfs/cli:0.1.0
make shell
```

调用方式与目录约定见 [`cli/README.md`](cli/README.md)。
