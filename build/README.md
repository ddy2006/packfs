# 数据库 schema

新设计采用两层数据库：

| 文件 | 数据库 | 用途 |
|------|--------|------|
| `sqlite/dataset_schema.sql` | 每个 dataset 一个 SQLite | `t_dataset` / `t_file` / `t_shard`(DATA) / `t_shard_replica` / `t_segment`；计划与构建结果 |
| `postgres/arcset_schema.sql` | 全局 PostgreSQL | `t_dataset_ref` / `t_arcset` / `r_arcset_dataset_ref` / `t_shard`(DATA/EC/PAD) / `t_shard_replica` |

- dataset SQLite 在 `dataset mark-built` 后冻结；`arcset append` 不冻结。
- PostgreSQL 不保存 file/segment 明细；DATA shard 的 `file_size` / `sha256` 是快照。
- `t_fs_mount` 已废弃，仅为兼容旧库保留 DDL；新挂载不写该表。
- `t_shard.logical_path` 是规范相对路径；`t_shard_replica` 记录物理副本。
- 无跨库外键；逻辑键为 `dataset_uid` + `dataset_seq`。
- `postgres/Dockerfile` 直接初始化 `postgres/arcset_schema.sql`。
- `compose.yaml` 构建并启动 PostgreSQL 容器（镜像 `packfs/database:local`）：

```sh
docker compose -f build/compose.yaml up -d --build
docker compose -f build/compose.yaml ps
export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable'
```

数据卷为 `build_packfs-pgdata`；首次启动时执行 `arcset_schema.sql`。修改 schema 后需重建卷：

```sh
docker compose -f build/compose.yaml down -v
docker compose -f build/compose.yaml up -d --build
```

- 旧单库 schema 已移除，构建和运行只使用上述两层 schema。
