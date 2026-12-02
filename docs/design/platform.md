# 平台与质量

> 2026-12 目标设计：命令与测试计划按数据面/元数据面拆分；目标命令见 [commands-db.md](commands-db.md)。

## 1. PostgreSQL

现状（2026-11-14）：核心链路与 API/WebUI 已切到两层存储；目标设计增加 `t_shard_replica`、`logical_path` 和增量导入。

仍需补：

- PG schema 版本化迁移；`build/postgres/arcset_schema.sql` 为初始化脚本，`internal/db/postgres_schema.sql` 为嵌入式测试副本，两者必须同步。
- PG 集成测试已补基础（临时 schema）；仍缺故障注入与高并发测试。
- 数据面/元数据面命令拆分后，旧命令 `shard make/validate`、`dataset unpack`、`arcset build-data/make-ec/recover` 将移除。
- `arcset show/expand` 与 `--ec-parallel` 已实现；expand/create 有测试，show 与并行编码仍缺专门断言。
- 挂载记录不再写 `t_fs_mount`；`t_fs_mount` 废弃。`fs mount`/`fs umount`/`fs list` 以 OS 挂载表为准；`fsck` 已实现。

## 2. 测试缺口

- `internal/api`：已有 dataset 无 PG 冒烟测试、arcset + PG 全流程 httptest 测试。
- `internal/arcset`：PG Store 生命周期测试（create/append/idempotency/shards/replicas）。
- `internal/dataset` / `datasetops`：DatasetStore 生命周期、create plan/import-shard/mark-built。
- `internal/arcsetops`：create/expand/ParseBytes；append/import-shard/import-data 由 metadata 测试覆盖。
- `internal/ec`：多 chunk 的流式 encode/verify/reconstruct 正确性；尚无硬性内存上限断言和 100GB 基准。
- `internal/builddata`：placement 单元测试；PG 下的幂等、删除 PG 行后的崩溃重试测试。
- `internal/fuse`：dataset 索引/DirTree、arcset 跨库索引、bin/tar 读取、跨 shard、Open 检查测试；Linux FUSE3 真实挂载已验收，本机 macFUSE 仍阻塞。
- `internal/db`：仍缺 dataset SQLite schema、PG schema、迁移测试。
- 故障注入：已覆盖 placement 单行缺失重试；仍缺 PG 写入中途失败、进程中断等更强故障注入。
- WebUI：无浏览器自动化；API 层已覆盖。

## 3. 文档同步

已同步：

- `docs/design/shard-location.md`、`commands-db.md`、`storage-architecture.md`、`arcset-lifecycle.md`、`downstream-handoff.md`、`packaging.md` 已按数据面/元数据面目标更新。
- 根 `README.md` 快速开始已改为新命令。
- `docs/todo.md` 增加 2026-12 目标实施清单。

仍待同步：

- 代码目录下的 `CLAUDE.md` / `README.md` 当前仍描述已实现代码；实现切换时同步。
- `docs/design/api-webui.md`、`fuse.md` 的端点/路径细节待实现时更新。
- `examples/astro/` 脚本待按新 CLI 改造。

## 4. 自动补全

- 为 `--dataset-db`、`--arcset-id`、`--id`、`--dataset-seq`、`--stripe-seq`、`--partition` 增加 `ValidArgsFunction` / `RegisterFlagCompletionFunc`。
- dataset 候选从本地注册表或目录扫描；arcset 候选从 PG 查询；失败时静默返回空。
- 低风险，可独立于其他设计先做。

## 5. shard verify 批量化

- `shard verify` 支持 dataset 作用域和 arcset 作用域；替代旧 `shard validate`。
- dataset 作用域校验 DATA shard 存在、大小、SHA-256。
- arcset 作用域校验条带完整、padded_size、EC；输出汇总报告。
- `arcset validate` 负责把校验结果写入 health/status。

## 待决问题

1. PG 的部署、备份、高可用与连接配置。
2. 测试是否进 CI（GitHub Actions）？PG 容器与 FUSE 测试如何处理？
3. 自动补全是否列为 P0？
4. 数据面命令是否需要 `--task-file` 以支持无 DB 权限节点。
