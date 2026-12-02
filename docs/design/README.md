# packfs 概要设计（讨论稿）

> 2026-10-23 起，缺口与后续功能先在此做概要设计。每篇只回答“现状 → 目标 → 设计要点 → 待决问题”，确认后再实现。
> **文档约定**：packfs 单向面向“下游存储系统”，不感知其具体实现，也不出现其产品名；讨论稿同样只使用“下游存储系统”。

## 模块边界

- **packfs**：文件 → dataset SQLite → shard → EC → arcset（completed）+ arcset.json。只做数据处理与命名，不碰下游介质硬件。
- **下游存储系统**：arcset 注册 → 分区/介质分配 → 写入/取回 → 校验/故障恢复。
- **解耦接口**：shard 文件命名 + `arcset.json`。命名决定 shard 属于哪个分区（介质）；packfs 不感知 barcode、槽位、驱动器。
- packfs 的 `T_tape`、`R_shard_tape`、`arcset.taped` 属于历史遗留，标记废弃，后续迁移删除。

## 文档索引

| 文档 | 内容 | 优先级 | 状态 |
|------|------|--------|------|
| [storage-architecture.md](storage-architecture.md) | 两层数据库：dataset SQLite + 全局 PostgreSQL | P0 | 已确认 |
| [shard-location.md](shard-location.md) | 固定目录、逻辑 shard/物理副本、定位、交接、增量构建 | P0 | 已实现（核心） |
| [ec-streaming.md](ec-streaming.md) | 100GB shard 的流式 EC 编解码/恢复/校验 | P0 | 已确认 |
| [glossary.md](glossary.md) | 分区/分区组/条带等术语统一 | P0 | 已确认 |
| [arcset-lifecycle.md](arcset-lifecycle.md) | arcset 定义、容量模型、构建/校验/恢复状态机、命名 | P0 | 已实现（核心） |
| [commands-db.md](commands-db.md) | 数据面/元数据面命令、DB 字段、实施顺序 | P0 | 已实现（核心） |
| [downstream-handoff.md](downstream-handoff.md) | 命名契约、manifest、分区映射 | P0 | 讨论中 |
| [fuse.md](fuse.md) | mount/unmount/fsck、arcset 挂载、OS 挂载表 | P0 | 已实现（Linux 实测通过） |
| [api-webui.md](api-webui.md) | API 端点、WebUI 页签、剩余缺口 | P0 | 已实现（核心） |
| [packaging.md](packaging.md) | 压缩校验、输出目录、分组计划、并行、ISO、scalebox | P1 | 目标设计（待实现） |
| [platform.md](platform.md) | PostgreSQL、测试、文档同步、补全 | P1 | 部分实现 |

## 文档权威来源

同一主题只保留一个权威定义，其他文档链接，不再重复：

| 主题 | 权威文档 | 说明 |
|------|----------|------|
| 两层存储总览、schema 清单 | [storage-architecture.md](storage-architecture.md) | DDL 最终以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql` 为准 |
| 固定目录、规范路径、partition、副本、定位、交接、增量 | [shard-location.md](shard-location.md) | 目标模型；与旧文档相关章节冲突时以本文为准 |
| 命令语义、状态矩阵 | [commands-db.md](commands-db.md) | |
| arcset 生命周期、容量、EC/PAD、状态机 | [arcset-lifecycle.md](arcset-lifecycle.md) | |
| 命名契约、`arcset.json` | [downstream-handoff.md](downstream-handoff.md) | |
| 打包格式、分组、并行 | [packaging.md](packaging.md) | `.def` 已移除，分组计划落在 `t_shard`/`t_segment` |
| 总览 | [../design.md](../design.md) | 只保留概要，细节链接到专题 |
| 术语 | [glossary.md](glossary.md) | |
| 历史方案 | [../refactoring-plan.md](../refactoring-plan.md) | 已废弃，仅存档 |

## 目标 CLI（2026-12，已实现核心）

- 数据面：`shard pack`、`shard unpack`、`shard ec`、`shard pad`、`shard recover`、`shard copy`、`shard verify`、`shard path`。
- dataset 元数据面：`dataset create`（只写计划）、`dataset import-shard`、`dataset add-replica`/`remove-replica`、`dataset mark-built`、`dataset list-shards`。
- arcset 元数据面：`arcset create`、`append`、`import-shard`、`import-data`、`import-ec`、`add-replica`/`remove-replica`、`validate`、`expand`、`export`。
- `--dataset-db` 缺省为当前目录的 `./dataset.db`。
- 旧命令 `shard make/validate`、`dataset unpack`、`arcset build-data/make-ec/recover` 不保留。

## 当前代码状态（2026-11-14）

> 以下为旧实现基线，仅用于对照；目标 CLI 见上节和 `commands-db.md`。

已实现并通过 `examples/astro` 验收：

- dataset：独立 SQLite、`dataset create`、`--gen-only`、`dataset mark-built`、`dataset unpack`、`dataset list`（扫描 `--db-dir`）
- shard：`shard make` 读取 `# dataset_db`，写 dataset SQLite 的 shard/segment
- arcset：PG `create` / `append` / `build-data` / `make-ec` / `validate` / `expand` / `recover` / `export` / `list` / `show`
- EC：分块流式编码、恢复、校验；默认 chunk 8MiB，`make-ec` 支持 `--ec-parallel`
- FUSE：dataset/arcset 索引、bin/tar 读取、`fs mount/list/umount/fsck`、OS 挂载表、API/WebUI 文件系统页签已落地；Linux FUSE3 真实挂载验收通过（dataset/arcset 读取、写拒绝、卸载）
- API/WebUI：`packfs serve` 已切到 dataset SQLite + PG；dataset/arcset/shard/EC/文件系统端点已实现，WebUI 管道与表单已适配
- examples：`pack-serial.sh` 与 `full-pipeline.sh --with-ec` 已改为新 CLI；全流程通过

尚未完成：

- 本机 macOS + osxfuse 环境仍无法完成真实挂载；Linux FUSE3 已验收，索引、读取、fsck 已有测试。
- 尚无 100GB 级内存基准、PG schema 迁移测试和 WebUI 浏览器自动化。
- `shard validate` 的 bin 路径仍依赖旧全局库。
- ISO 保留现有代码但不纳入新功能；shard 级压缩可挂载但每次读取全量解压。
- 2026-12 目标模型已实现核心链路：`dataset create` 计划化、`shard pack`、`dataset import-shard/mark-built`、`arcset append` 不冻结、`arcset import-data/import-ec`、`shard path/copy/verify/ec/pad/recover`；`examples/astro` 已迁移并通过全流程验收，WebUI 仍待迁移。

已移除旧命令：`dataset validate` / `dataset finalize` / `arcset rebuild` / `shard make-ec` / `shard recover`。2026-12 目标还会移除 `shard make` / `shard validate` / `dataset unpack` / `arcset build-data` / `arcset make-ec` / `arcset recover`。

## 本轮确认的设计方向

> 以下 40 条是截至 2026-11-14 的实现基线。2026-12 起的固定目录、副本、定位与增量构建以 [shard-location.md](shard-location.md) 的目标模型为准；与下表冲突的条目（如 append 冻结、build-data 移动、dataset 挂载限制、dataset_key 长度等）在实现阶段统一修订，不在本表逐条维护。
>
> 冲突条目重点：第 7/13/29/30/35 条，以及文档中与 `t_shard_replica`、`logical_path`、`$STORE_ROOT` 相关的描述。

1. packfs 不感知下游实现，shard 命名是唯一的分区接口。
2. arcset 定义包含 EC `k+m`（工程约束 `k+m ≤ 24`）、`group_count`、单分区介质容量；可用数据容量 = `k × group_count × partition_capacity`。packfs 不关心介质是磁带还是磁盘、是否压缩。
3. 状态机覆盖：定义 → 构建数据 shard → 构建 EC shard → 校验通过 `completed` → 取回后校验 / recover；`completed` 仍可 append / expand。
4. `arcset append` 要求 dataset SQLite `status=built`，不要求其他 finalize；构建过程中可边 build 边加入（lazy）。（目标：允许 `building`；append 不冻结）
5. PAD shard 要写下游介质（仅 `m>0`）；packfs 侧生成 0 字节空文件。
6. 命名分两阶段：dataset 阶段文件名不受限制；arcset 阶段用 partition 目录（默认 2 位、最大 3 位）+ seq 前缀：`<partition>/<seq>D-<dataset_key>-<原名>`、`<partition>/<seq>E.<ext>`、`<partition>/<seq>P.<ext>`；每个 partition 目录内 seq 唯一递增。
7. `dataset_key` 缺省为 `ds<dataset_uid 前 8 位>`（如 `ds3f2a1c9b`），可通过 `--dataset-key` 显式指定；冲突直接报错。
8. dataset 增加 `shard_sort_regex` / `shard_sort_index` 属性，从 shard 文件名提取排序键；无别名，无配置时按 `seq`。排序只决定 dataset 内逻辑顺序，arcset 的 partition/stripe/pos 在 `arcset import-shard` / `import-data` 时重新计算；首版不支持跨 arcset 迁移。
9. 条带 `seq` / `pos` 统一 0-based。
10. 每个 partition 计算 `available_capacity`（剩余容量），按 shard 实际压缩后大小更新。
11. 新增 dataset 时优先复用 PAD 位置，并对受影响的整个 stripe 重新计算 EC。
12. 填充顺序：先填满 group 0 的 stripe 0..N，再填 group 1；全部用满时直接报错，必须显式 `arcset expand`。
13. 单次 dataset→arcset 使用**移动**；一个 dataset 只加入一个 arcset。需要多份归档时，重新创建 dataset；是否保留原始数据作为后续可选功能，不在首版实现。（目标：只写 placement/replica，不移动文件）
14. arcset 增加 `layout`（默认 `raid3` 固定 / `raid5` 每 stripe 旋转 1 位）、`partition_width`（默认 2，最大 3）、`seq_width`（默认 3，允许 1..5）；两者创建后不可修改，超上限报错；`seq` 写入数据 shard 文件名。
15. 新设计统一 0-based，不兼容现有 DB 的 1-based，旧库通过重建迁移。
16. raid5 容量与 PAD 复用已确认；EC shard 大小取同条带最大 shard。
17. `layout` 创建后不可修改，变更需新建 arcset。
18. 取消 `finalize`；`arcset export` 是显式按需命令，只生成 `arcset.json`。
19. `--target=data` 恢复后：`status=completed`，`health=ok`，置 `parity_degraded=true`。
20. `building/ec` 期间 append 返回 busy，由 router 在 EC 完成后重试；不记录排队标志。
21. packfs 暂不实现流水线编排；EC 操作按 stripe 幂等，供外部调度器调用。
22. arcset 状态采用分层模型：`status`（`defined` / `building` / `completed`）/ `build_phase` / `health` / `parity_degraded`。
23. `completed` 后可继续 append/expand，下游在 arcset 变化后重新导入。
24. `--ec` 支持 `k`（无 EC，`m=0`）和 `k+m`；无 EC 时不生成 EC/PAD，最后一条带可不足 k，`validate` 只做数据校验并置 `completed`。
25. append 要求 dataset 与 arcset 的 `format` / `compress` / `shard_max_bytes` 三项一致；不一致时报错，需新建 dataset。
26. 首版不实现 `dataset rebuild`；参数不一致时重新创建 dataset。
27. FUSE 支持 dataset / arcset 只读挂载；arcset 根目录为 `<dataset_key>/`；arcset 挂载要求 PG 与 dataset SQLite 可访问，DB 有记录即可列目录，读取时 shard 缺失返回 `ENOENT`。（目标：dataset 挂载可回退 PG 副本）
28. 存储分两层：每个 dataset 一个 SQLite 文件（file/segment/DATA shard），arcset 元数据放全局 PostgreSQL；无跨库外键，只用 `dataset_uid` + `seq` 逻辑引用。
29. `dataset_uid` 本地生成 UUID；PG 的 `t_dataset_ref` 记录 `uid` / `sqlite_path`；`dataset_key` 缺省取 UID 去连字符后的前 8 位。（目标：dataset SQLite 默认 `./dataset.db` 或 `$STORE_ROOT/datasets/<key>/dataset.db`）
30. build 完成 = 所有 DATA shard 构建完成，`t_dataset.status=built`；`--gen-only` 由外部 `shard make` 全部完成后执行 `dataset mark-built` 置 `built`；首次 arcset 注册成功后冻结 SQLite。（目标：`dataset create` 只写计划；`dataset mark-built` 冻结）
31. PG 的 `t_shard` 保存 DATA/EC/PAD；DATA 的 `file_size` / `sha256` 是从 dataset SQLite 复制的快照；行存在即已写入。
32. 不记录 relation 的 registered/absorbed 状态；DATA shard 数量表示 `import-data` 是否完成。
33. recover 重建的 DATA shard checksum 必须与记录一致；只更新 PG 的 `last_check` 和 arcset `health`。
34. `arcset export` 产物只有 `arcset.json`；不复制 dataset SQLite，不生成 arcset 范围 `packfs.db`。
35. dataset 挂载只支持未吸收的 dataset；吸收后只能 arcset 挂载。（目标：dataset 挂载可按副本回退 PG）
36. 挂载不写数据库；`t_fs_mount` 废弃。`fs list` / `fs umount` 以本机 OS 挂载表为准；dataset SQLite 只读。
37. EC 编码/恢复/校验必须分块流式，禁止整 shard 读入内存；默认 chunk 8MiB，内存约 `(k+m) × chunk`。
38. 同一 arcset 的控制面操作由 scalebox router 串行化；packfs 不内置 arcset 锁，数据面 stripe 可并行。router 实现与故障恢复由 scalebox 项目负责，不在 packfs 范围。
39. 跨节点时 `sqlite_path` 只需对 router/执行节点可见，由 scalebox 负责共享或同步；packfs 不做跨节点复制。
40. 冻结与注册非原子可接受：append 幂等、重试补冻结；放弃时人工恢复权限或新建 dataset。（目标：冻结在 `dataset mark-built`）

## 待确认的核心问题

1. PG 的部署、备份与高可用方案（后续再定）。
