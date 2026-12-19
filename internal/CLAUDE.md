# CLAUDE.md

This file provides guidance to Claude Code when working in `internal/`.

> **2026-12 设计**：dataset 计划与 `t_shard_replica` 简化模型见 `docs/design/shard-location.md`，命令拆分见 `docs/design/commands-db.md`。dataset 定稿后不依赖副本记录，arcset complete 清空 PG 副本；支持对象存储规范根（全局文件优先）。核心链路已切换；旧全局 SQLite Store、`.def` 解析器、`makeec` 和 `recoverec.Run` 已删除；WebUI 已拆为独立 `cmd/webui`，REST handler 在 `cmd/webui/handler`。

## 领域模型

```
dataset SQLite ──dataset_uid──> PG t_dataset_ref ──r_arcset_dataset_ref──> arcset
       └── DATA shard ──> segment ──> file
```

| 包 | 存储 | 说明 |
|----|--------|------|
| `checksum` | 无 | BLAKE3-256 算法常量、hasher、官方测试向量 |
| `dataset` | dataset SQLite：`t_dataset`、`t_file`、`t_shard`(DATA)、`t_shard_replica`(仅构建期)、`t_segment` | 不可变文件集合，`CreateFromDir` 扫描目录创建计划 |
| `datasetops` | dataset SQLite | CLI/API 共享的 create、import-shard、mark-built、scan；可选 PG 摘要更新 |
| `datasetreg` | PG | dataset 摘要（`t_dataset_ref`）与 dataset 级 shard 摘要（`t_dataset_shard_summary`）登记/同步、`last_access_at` 更新 |
| `arcset` | PG：`t_arcset`、`t_dataset_ref`、`r_arcset_dataset_ref`、`t_stripe`、`t_shard`、`t_shard_replica`(临时/额外副本) | 多 dataset 的聚合容器；`t_shard` 只引用 `t_stripe` |
| `arcsetops` | PG + dataset SQLite | CLI/API 共享的 create、append、complete、expand |
| `shard` | dataset SQLite + PG | dataset 层构建 DATA shard；arcset 层管理 DATA/EC/PAD 布局 |
| `shardio` | 文件 | bin 打包双路径、分块 I/O、buffer 复用、写时 checksum、原子发布 |
| `builddata` | dataset SQLite + PG | 按 `dataset_seq` 计算 logical placement；目标槽位为 PAD 时替换并失效 EC；只写元数据，不移动文件 |
| `recoverec` | PG + 文件 | 流式恢复；`RunStripe` 按 stripe 恢复全部坏 DATA |
| `validate` | PG + 文件 | stripe 级 DATA checksum；不读 EC、不做 RS；不写 health/status（见 `docs/design/validate.md`） |
| `stripeops` | PG | `stripe list/show` 只读查询与派生状态 |
| `shardverify` | 文件 | DATA/EC/PAD 逐副本校验；priority 回退、checksum、PAD `size=0`；供 verify/validate/recover 共用 |
| `export` | PG | 生成 arcset.json |
| `fuse` | dataset SQLite + PG + 文件 | 只读 FUSE 索引、目录树、segment 读取 |
| `fsops` | dataset SQLite + PG + OS 挂载表 | CLI/API 共享的挂载准备、OS 挂载表、卸载 |
| `fsck` | dataset SQLite + PG + 文件 | 只读完整性检查 |

依赖方向：`shard` → `arcset`（使用 `SegmentDesc`），`arcset` 直连 `t_file` 查询。

当前实现：`dataset` 包有 `DatasetStore` 操作每个 dataset 的 SQLite；arcset 层（`t_dataset_ref`、`t_arcset`、`r_arcset_dataset_ref`、`t_stripe`、`t_shard`、`t_shard_replica`）走 `arcset.PGStore`；`datasetreg` 负责 dataset 摘要与 `t_dataset_shard_summary` 的登记/同步/补登记及 `last_access_at` 更新。副本类型为 `global`/`node`/`object`（移除 `offline`）；`dataset mark-built` 清空 SQLite 构建期副本，`arcset complete` 清空 PG 副本；`location` 统一处理规范路径回退与对象存储规范根。`t_fs_mount` 已废弃，挂载不写数据库。CLI 与 API 共享 `datasetops` / `arcsetops` / `fsops` / `fsck`，避免重复业务逻辑。无跨库外键，用 `dataset_uid` + `dataset_seq` 逻辑关联。旧的 `SQLiteStore` / `OpenSQLite` 已删除。

## 包约定

```
internal/<package>/
├── <package>.go      # 领域模型 struct
├── store_dataset.go  # dataset 层 SQLite Store
├── store_pg.go       # PGStore（arcset 层）
├── create.go         # 创建业务逻辑
```

- dataset Store 使用 `*sql.DB` 注入；PG Store 使用 `*pgxpool.Pool`。
- Create 方法通过 `result.LastInsertId()` 回写对象 ID。
- nullable 字段 scan 时用 `sql.NullString` / `sql.NullTime` / `sql.NullInt64`。
- 批量写入用 `BatchAddFileRecords`（多值 INSERT，缺省 199 行/批），比逐条 INSERT 快 10x 以上。环境变量 `PACKFS_BATCH_INSERT` 可调整批大小。

## 技术栈

- 错误处理：`github.com/kaichao/gopkg/errors`（`errors.E` / `errors.WrapE` / `errors.NewUsage`）
- 日志：`github.com/sirupsen/logrus`
- SQLite：`github.com/mattn/go-sqlite3`，占位符用 `?`
- 压缩：`github.com/klauspost/compress/zstd`、`github.com/ulikunitz/xz`
- schema 嵌入：`internal/db/dataset_schema.sql`、`internal/db/postgres_migrations/*.sql`

## 数据库

- dataset：每个 dataset 一个 SQLite，入口 `internal/db.OpenDatasetSQLite(path, readOnly)`；新文件自动应用 `dataset_schema.sql`。
- arcset：全局 PostgreSQL，入口 `internal/db.OpenPostgres(ctx)` / `PACKFS_PG_URL`；`arcset.PGStore`。
- schema 源文件：`build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql`（v1 baseline）；PG 后续迁移在 `internal/db/postgres_migrations/000N_*.sql`，用 `packfs db migrate` 应用。
- 旧全局 `SQLITE_DB` / `OpenSQLite` 已删除；新代码不要依赖。
