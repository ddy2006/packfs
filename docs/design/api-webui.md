# API / WebUI

> 状态（2026-12）：WebUI/API 尚未迁移到数据面/元数据面命令。当前端点仍对应旧 CLI；目标端点见下文，未实现前不要按目标能力验收。命令语义见 [commands-db.md](commands-db.md)。

## 现状

- `internal/api` 使用 dataset SQLite + PostgreSQL；`packfs serve --db-dir=...` 启动。
- dataset 端点扫描 `--db-dir` 下的独立 SQLite；arcset 端点使用 `PACKFS_PG_URL`。
- 未配置 PG 时 dataset 功能可用，arcset 端点返回 503。
- WebUI 管道末端为“移交下游存储”，不展示介质/磁带状态。
- 长操作（`build-data` / `make-ec` / `recover` / `export`）仍为同步调用。

### 当前 legacy 端点（迁移时删除）

| 方法 | 路由 | 说明 |
|------|------|------|
| GET | `/api/health` | 进程、PG、dataset 目录状态 |
| GET | `/api/datasets` | 扫描 dataset 目录 |
| POST | `/api/datasets` | 创建 dataset；`gen_only` 字段已废弃，实际只写计划 |
| GET | `/api/datasets/{uid}` | dataset 详情 |
| GET | `/api/datasets/{uid}/files` | 文件清单 |
| GET | `/api/datasets/{uid}/shards` | DATA shard + segment |
| POST | `/api/datasets/{uid}/mark-built` | 校验 shard 并置 `built` |
| POST | `/api/datasets/{uid}/make-shards` | 旧 `--gen-only` 生成 shard；待删除 |
| POST | `/api/datasets/{uid}/unpack` | 解包整个 dataset |
| GET | `/api/shards?dataset_uid=...` | dataset shard 列表 |
| GET | `/api/shards?arcset_id=...` | PG shard 列表 |
| GET / POST | `/api/arcsets` | arcset 列表 / 创建 |
| GET | `/api/arcsets/{id}` | arcset 详情 + dataset relation |
| POST | `/api/arcsets/{id}/append` | 注册 dataset；当前实现会冻结，目标不冻结 |
| POST | `/api/arcsets/{id}/build-data` | 旧 placement 入口；待删除 |
| POST | `/api/arcsets/{id}/make-ec` | 旧 EC 生成入口；待删除 |
| POST | `/api/arcsets/{id}/validate` | `stage=data|ec|all` |
| POST | `/api/arcsets/{id}/expand` | 增加 `group_count` |
| POST | `/api/arcsets/{id}/recover` | 旧恢复入口；待删除 |
| POST | `/api/arcsets/{id}/export` | 生成 `arcset.json` |
| GET | `/api/arcsets/{id}/shards` | PG shard 列表 |
| GET | `/api/arcsets/{id}/plan` | 实际条带布局（WebUI EC 预览） |
| GET | `/api/fs/mounts` | 本机 OS 挂载表中的 packfs 挂载 |
| POST | `/api/fs/fsck` | 只读完整性检查（dataset 或 arcset） |
| POST | `/api/simulate` | 生成仿真数据 |

`POST /api/fs/fsck` 返回 `target` / `shards` / `files` / `issues` / `ok`；arcset 的 `files` 为所有关联 dataset 文件数之和。

旧兼容路径 `/api/ec/plan/{id}`、`/api/ec/encode/{id}`、`/api/ec/recover/{id}` 随旧 EC 入口一起删除。

### 尚未实现

- 单 shard 详情 / 单 shard 校验 / 单 shard 解包端点。
- dataset / arcset 删除端点（级联范围待定）。
- `arcset rebuild`（首版不实现）。
- FUSE 挂载/卸载 API；挂载仍用 CLI，API 只提供本机挂载列表和 fsck。
- 异步任务/轮询；长操作同步阻塞。

## 目标 API（未实现）

| 方法 | 路由 | 说明 |
|------|------|------|
| POST | `/api/datasets` | 只创建计划（`t_file` + `t_shard(planned)` + `t_segment`） |
| GET | `/api/datasets/{uid}/shards?state=planned|packed` | 查询计划/packed 状态 |
| POST | `/api/datasets/{uid}/import-shard` | 导入 `shards.tsv` / `replicas.tsv` |
| POST | `/api/datasets/{uid}/add-replica` / `remove-replica` | 构建期副本登记/删除 |
| POST | `/api/datasets/{uid}/mark-built` | 校验并冻结 dataset |
| POST | `/api/arcsets/{id}/append` | 注册 dataset，不冻结 |
| POST | `/api/arcsets/{id}/import-shard` | 逐 shard 登记 DATA placement |
| POST | `/api/arcsets/{id}/import-data` | 批量对账/补漏 |
| POST | `/api/arcsets/{id}/import-ec` | 导入 EC/PAD 元数据 |
| POST | `/api/arcsets/{id}/add-replica` / `remove-replica` | 交接后副本登记/删除 |
| POST | `/api/arcsets/{id}/validate` | 校验并更新 health/status |

`shard pack`/`shard ec`/`shard pad`/`shard copy` 是数据面命令，由 worker/CLI 执行，不通过 WebUI 同步调用；WebUI 只展示任务与元数据状态。

迁移完成后的端点应只保留本节列表，删除“当前 legacy 端点”中的旧入口。

## WebUI

当前（legacy）：

- Dataset 页签：创建（含已废弃的 `--gen-only`）、Mark Built、查看 shard、解包。
- Shard 页签：按 dataset UID 查看 DATA shard 与 segment；可对旧 `--gen-only` dataset 生成 shards。
- Arcset 页签：创建、append dataset、列表显示 `status/build_phase/health/parity_degraded`、容量。
- EC 页签：按 PG 布局展示 data/EC/PAD；支持 `build-data`、`make-ec`、`validate`、`export`、`expand`、`recover`。
- 文件系统页签：展示本机 packfs 挂载和 fsck 结果；不触发挂载/卸载。
- 不展示介质/磁带状态；也不展示外部流水线任务进度。

目标：

- Dataset 页签只创建计划，展示 `planned/packed`，通过 `import-shard` 导入数据面结果。
- Arcset 页签通过 `import-shard` / `import-data` / `import-ec` 接收 placement 和 EC 元数据。
- `shard pack/ec/pad/copy` 只展示等效 CLI 命令，不在 WebUI 同步执行。
- 移除 `--gen-only`、`make-shards`、`build-data`、`make-ec`、`recover` 按钮。

## 约定

- API 与 CLI 共用 `datasetops` / `arcsetops` / `builddata` / `validate` / `recoverec` / `export`，不复制业务逻辑。
- 迁移后 `makeec` 和 `recoverec.Run` 应随旧端点删除，数据面使用 `ecbuild` 和 `recoverec.RunData`。
- dataset 操作直接打开对应 SQLite；arcset 操作访问 PG。
- API 使用 serve 的单一 `--db-dir` 定位 dataset；请求体不接受 `db_dir`，避免 UID 与目录失配。
- 解包路径经 `safeJoin` 校验，禁止绝对路径和 `..` 越界。
- 长操作暂按同步执行；任务化留给外部流水线。

## 待决问题

1. arcset delete 的级联范围：只删 PG/目录，还是同时删除 dataset SQLite？
2. 解包是否允许覆盖？默认目标目录规则？
3. WebUI 是否需要触发下游移交（调用外部 API），还是仅生成 manifest 由人工导入？
4. 长操作是否需要异步任务/轮询，还是同步阻塞？
5. FUSE 挂载始终由 CLI 触发；serve 只提供本机挂载列表和 fsck。
