# WebUI 串行 job 设计（MVP）

> 状态：2026-12 MVP 已实现。
> 范围：`packfs-webui` 内的单机、串行全流程 job。生产环境的并行打包、分布式 worker、重试与持久化由 scalebox 流水线负责，不在本文范围内。

## 1. 目标与非目标

### 目标

- 在 WebUI 中提交一次串行全流程：
  `dataset create → shard pack → dataset import-shard → dataset mark-built → shard verify
  → arcset create → arcset append → arcset import-data-shard
  → [stripe pad / arcset import-parity → stripe ec / arcset import-parity]
  → stripe validate → arcset complete`
- 提供最小的 job 接口：创建、查询、日志、取消。
- 元数据步骤直接调用 `internal` 业务层，不绕 CLI。
- 数据面步骤调用 `packfs` CLI，由 WebUI 进程内的 Runner 执行。
- 不新增 PostgreSQL 表，不引入任务队列；job 状态保存在 WebUI 进程内存。
- 保持 CLI 为单机命令行工具，不新增 `packfs serve`。

### 非目标

- 多节点调度、并行 shard pack、EC 并行、失败自动重试、断点续跑。
- WebUI 重启后的 job 恢复。
- 生产级认证、多租户、审计、配额。
- 真正的 `arcset freeze`；`completed` 只表示布局完整、可导出，不表示全量 checksum/EC 校验通过。
- `object` URI 副本的自动 staging；`offline` 副本类型已移除，磁带/离线位置由下游或 scalebox 处理。

## 2. 架构

```text
Browser
  │  REST /api/jobs
  ▼
packfs-webui
  ├── job.Manager          # 内存 job 表、单 job 互斥、状态/日志
  ├── pipeline.Runner      # 串行步骤编排
  │     ├── metadata step  → internal/datasetops, arcsetops, builddata, validate
  │     └── data step      → exec.Command(packfs shard ...)
  └── handler              # 参数校验、REST 响应
          │
          ▼
     packfs CLI（同镜像或同容器）
```

设计边界：

- WebUI 是控制面；数据面文件由 CLI 读写。
- WebUI 和 CLI 必须在同一文件系统命名空间内，能访问相同的绝对路径。
- `packfs` 二进制与 `packfs-webui` 来自同一源码版本；WebUI 镜像必须包含 CLI 二进制，或通过 `PACKFS_BIN` 指向可执行文件。
- 生产环境不需要这套内存 job；scalebox 直接调度 CLI/worker。

## 3. Job 模型

### 3.1 数据结构

```go
type Job struct {
    ID          string
    Type        string // dataset_pipeline | full_pipeline
    Status      string // running | succeeded | failed | canceled
    CurrentStep string
    Steps       []Step
    Params      map[string]any
    Result      map[string]any
    Error       string
    Logs        []string // bounded ring buffer
    CreatedAt   time.Time
    StartedAt   time.Time
    FinishedAt  time.Time
}

type Step struct {
    Name       string
    Status     string // pending | running | succeeded | failed | canceled | skipped
    StartedAt  time.Time
    FinishedAt time.Time
    Result     map[string]any
    Error      string
}
```

- `Job` 和 `Step` 只保存在内存，进程退出即丢失。
- 每个 job 预先生成步骤列表；未执行到的步骤为 `pending`，失败后的步骤置 `skipped`。
- 日志使用有界环形缓冲（默认保留最近 2000 行），避免长时间 pack 占满内存。
- `Manager` 只允许一个 active job；已有 job 运行时，新请求返回 `409 JOB_BUSY`。
- 不提供重试/恢复接口；失败后重新提交会创建新的 dataset 和 arcset，不做幂等复用。

### 3.2 Job 类型

| 类型 | 步骤 |
|------|------|
| `dataset_pipeline` | dataset create → pack → import → mark-built → verify |
| `full_pipeline` | dataset_pipeline + arcset create/append/import-data-shard + 可选 EC + validate + complete（可选 export） |

`full_pipeline` 的 `arcset.ec` 决定是否执行 EC 步骤：`k+0` 跳过 pad/ec；`k+m`（m>0）执行 pad 和 ec。

## 4. REST API

所有接口沿用现有响应格式：成功 `{ok:true,data}`，失败 `{ok:false,code,error}`。

| 方法 | 路径 | 说明 |
|------|------|------|
| `POST` | `/api/jobs` | 创建并立即启动 job；返回 `202` |
| `GET` | `/api/jobs` | 列出当前进程内的 job（按创建时间倒序） |
| `GET` | `/api/jobs/{id}` | job 详情和步骤状态 |
| `GET` | `/api/jobs/{id}/logs?offset=N` | 增量读取日志 |
| `POST` | `/api/jobs/{id}/cancel` | 请求取消；尽力终止当前 CLI |

### 4.1 创建 job

```json
{
  "type": "full_pipeline",
  "root_dir": "/data/source",
  "plan_file": "/data/plan.tsv",
  "name": "astro",
  "shard_root": "/data/packfs/datasets/astro/shard",
  "format": "tar",
  "compress": "",
  "group_regex": "ch([0-9]+)",
  "group_index": 1,
  "group_size": 40,
  "verify_checksum": true,
  "export": false,
  "arcset": {
    "name": "astro-ec",
    "target_root": "/data/packfs/arcsets/astro-ec",
    "ec": "4+2",
    "groups": 1,
    "layout": "raid3",
    "partition_width": 2,
    "seq_width": 3,
    "partition_capacity": "10GB",
    "shard_max_bytes": 10485760
  }
}
```

字段约束：

- `type` 必填，取值 `dataset_pipeline` / `full_pipeline`。
- `root_dir` 必填，必须是 WebUI 进程可读的绝对路径。
- `plan_file` 可选，必须是 WebUI 进程可读的绝对路径；填写后作为 `dataset create --plan-file` 的输入。不填时使用默认序号计划。
- `shard_root`、`arcset.target_root` 建议使用绝对路径；相对路径按 WebUI 进程工作目录解析，容易与 CLI 不一致。
- `full_pipeline` 必须提供 `arcset.name`、`arcset.target_root`、`arcset.ec`、`arcset.partition_capacity`。
- `ec` 使用现有 `k+m` 语法；`m=0` 表示不启用 EC。
- `verify_checksum` 缺省 `true`；`export` 缺省 `false`。`export=true` 时把 `arcset.json` 写到 `arcset.target_root`。
- 不接收任意 CLI 参数或任意命令字符串。

返回：

```json
{
  "ok": true,
  "data": {
    "job_id": "j-20261203-001",
    "status": "running"
  }
}
```

HTTP 状态：

- `202`：job 已启动。
- `400`：参数不合法或路径不可用。
- `409`：已有 job 在运行。
- `503`：`full_pipeline` 需要 PostgreSQL，但 WebUI 未配置 `PACKFS_PG_URL`。

### 4.2 查询与日志

`GET /api/jobs/{id}` 返回：

```json
{
  "ok": true,
  "data": {
    "id": "j-20261203-001",
    "type": "full_pipeline",
    "status": "running",
    "current_step": "dataset.pack",
    "steps": [
      {"name": "dataset.create", "status": "succeeded"},
      {"name": "dataset.pack", "status": "running"},
      {"name": "dataset.import", "status": "pending"}
    ],
    "result": {"dataset_uid": "...", "sqlite_path": "..."},
    "error": ""
  }
}
```

`GET /api/jobs/{id}/logs?offset=0` 返回：

```json
{
  "ok": true,
  "data": {
    "lines": ["...", "..."],
    "next_offset": 42,
    "dropped": false
  }
}
```

- `offset` 是上次返回的 `next_offset`；不传时从当前缓冲区最早一行开始。
- 日志超过保留行数时，`dropped=true`，调用方应重置到当前可读起点。

### 4.3 取消

`POST /api/jobs/{id}/cancel`：

- 调用 job 的 `context.CancelFunc`；CLI 通过 `exec.CommandContext` 终止。
- 正在执行的元数据步骤在下一个检查点返回；正在执行的 CLI 步骤尽力终止。
- 正在执行的步骤置 `canceled`，未执行步骤置 `skipped`，job 状态置 `canceled`；已完成的步骤不回滚。
- 取消是尽力而为，不保证立即终止子进程。

## 5. 步骤编排

### 5.1 `dataset_pipeline`

| 步骤 | 实现 | 说明 |
|------|------|------|
| `dataset.create` | `datasetops.Create` | 写 dataset 计划；输出 `dataset_uid`、`sqlite_path`、`shard_count`；`shard_root` 为空时使用 `<db-dir>/<uid>/shard`，避免多个 dataset 共用 shard 文件名 |
| `dataset.pack` | CLI `shard pack` | 按 `seq=0..shard_count-1` 串行执行，每个 seq 输出到 `<job-dir>/meta/<seq>` |
| `dataset.import` | `datasetops.ImportShard` | 逐 seq 消费 metadata 目录，写回 dataset SQLite |
| `dataset.mark_built` | `datasetops.MarkBuilt` | 校验全部 packed，置 `built` 并冻结 |
| `dataset.verify` | CLI `shard verify --dataset-db=<sqlite> [--checksum] --json` | 校验副本可用性；`verify_checksum=true` 时同时校验 BLAKE3 checksum；`ok=false` 或非零退出即失败 |

`dataset.pack` 和 `dataset.import` 都按 seq 串行；这是 MVP 的简化。生产 scalebox 可以并行 pack，再由 router 串行导入。

### 5.2 `full_pipeline` 的 arcset 部分

| 步骤 | 实现 | 说明 |
|------|------|------|
| `arcset.create` | `arcsetops.Create` | 记录 `arcset_id` |
| `arcset.append` | `arcsetops.Append` | 使用 dataset SQLite；不冻结 dataset |
| `arcset.import_data_shard` | `builddata.Importer.ImportShard` | 按 `dataset_seq` 逐个登记 DATA placement |
| `stripe.pad` | CLI `stripe pad` | 仅在 `ec` 的 `m>0` 时执行；按 stripe 循环 |
| `arcset.import_pad` | `arcsetops.ImportParity`（CLI `arcset import-parity`） | 导入 PAD 元数据 |
| `stripe.ec` | CLI `stripe ec` | 仅在 `m>0` 时执行；按 stripe 循环 |
| `arcset.import_ec` | `arcsetops.ImportParity`（CLI `arcset import-parity`） | 导入 EC 元数据 |
| `stripe.validate` | CLI `stripe validate` 或 `validate.Run` 按 stripe 循环，只读 DATA checksum | 不更新全局 health/status；失败返回失败 shard 数 |
| `arcset.complete` | `arcsetops.Complete` | 校验成功后执行；只查元数据，置 `completed`，不改 health |
| `arcset.export` | CLI `arcset export` | 可选；要求 `status=completed`；请求 `export=true` 时执行 |

注意：

- CLI 命令为 `arcset import-parity`。WebUI 的两个内部步骤 `arcset.import_pad` / `arcset.import_ec` 都映射到同一个导入逻辑。
- `full_pipeline` 只使用一个 `shard_max_bytes` 输入：以 `arcset.shard_max_bytes` 为准，服务端派生 dataset 侧的值；顶层字段可省略。`dataset_pipeline` 仍必须提供顶层 `shard_max_bytes`。`arcset.append` 会再次校验 dataset 与 arcset 一致。
- `m=0` 时跳过 `stripe.pad`、`arcset.import_pad`、`stripe.ec` 和 `arcset.import_ec`；这两个导入步骤都调用同一个 `arcset import-parity`。`stripe.validate` 仍按 stripe 校验 DATA。
- `stripe.validate` 不置 `completed`；校验成功后由 `arcset.complete` 显式置 `completed`，再执行可选 export。
- `completed` 只表示布局完整、可导出，不表示全量 checksum/EC 校验通过；UI 文案不要写“冻结”或“校验完成”。
- 如果需要真正的不可变 arcset，必须另立设计，新增 `frozen` 状态，不在本次实现。

### 5.3 步骤结果

每个步骤的 `Result` 保存后续步骤需要的值：

- `dataset.create`：`dataset_uid`、`sqlite_path`、`shard_count`。
- `dataset.pack`：`packed`。
- `dataset.import`：`imported`、`replicas`。
- `dataset.verify`：`shards`、`issues`。
- `arcset.create`：`arcset_id`、`partition_count`。
- `arcset.append`：`dataset_key`、`append_order`。
- `arcset.import_data_shard`：`imported`、`shards`。
- `arcset.import_pad` / `arcset.import_ec`：`imported`。
- `stripe.validate`：`stripes`、`failed_shards`。
- `arcset.complete`：`status`、`shards`。

job 的顶层 `Result` 汇总 `dataset_uid`、`sqlite_path`、`arcset_id`、`status`。

## 6. 执行细节

### 6.1 Job 工作目录

新增 `--job-dir` 参数，默认值按以下顺序：

1. `PACKFS_WEBUI_JOB_DIR`
2. `$PACKFS_STORE_ROOT/jobs`
3. `<db-dir>/../jobs`

每个 job 使用独立目录：

```text
<job-dir>/<job-id>/
├── meta/
│   ├── 0000/
│   ├── 0001/
│   ├── pad/
│   └── ec/
└── logs/          # 可选；MVP 日志在内存，文件仅用于排障
```

- WebUI 和 CLI 必须都能读写 `<job-dir>`。
- 容器部署时，`<job-dir>` 必须位于已挂载的同一绝对路径下。
- job 结束后默认保留目录，便于排查；清理策略后续再加。

### 6.2 CLI Runner

Runner 只接受步骤名和结构化参数，内部拼装 argv，不经过 shell：

```go
exec.CommandContext(ctx, packfsBin,
    "shard", "pack",
    "--dataset-db", sqlitePath,
    "--dataset-seq", strconv.Itoa(seq),
    "--metadata-out", metaDir,
)
```

要求：

- `PACKFS_BIN` 缺省 `packfs`；WebUI 镜像内应提供同版本二进制。
- `--dataset-db`、`--metadata-out` 等路径必须显式传递，不能依赖 CLI 默认的 `./dataset.db`。
- `PACKFS_PG_URL` 从 WebUI 进程环境继承，CLI 使用同一 DSN。
- stdout 单独捕获用于 JSON 结果解析，同时追加到 job 日志；stderr 直接追加到 job 日志。
- 退出码非零即步骤失败；错误信息包含命令、退出码和最后若干行日志。
- 不使用 shell 拼接，不接受浏览器传入的任意参数。

### 6.3 元数据步骤

以下步骤直接调用 `internal`，不执行 CLI：

- `dataset.create`、`dataset.import`、`dataset.mark_built`
- `arcset.create`、`arcset.append`、`arcset.import_data_shard`
- `arcset.import_pad`、`arcset.import_ec`（都调用 `ImportParity`）
- `stripe.validate`

这样可以复用 WebUI 现有错误处理和事务语义，避免 CLI 参数/输出成为 UI 契约。

## 7. 并发、失败与恢复

- 单进程只允许一个 active job；不做队列。并发提交返回 `409`。
- 步骤串行；任一步失败，job 置 `failed`，后续步骤 `skipped`。
- 不自动重试。失败后重新提交会创建新的 dataset/arcset；因为 `dataset create` 和 `arcset create` 不是幂等创建。
- WebUI 重启后内存 job 丢失；已生成的 dataset/arcset 和文件仍保留，但 job 状态不可恢复。
- 取消通过 context 传递；CLI 进程由 `CommandContext` 终止；不支持精细的步骤回滚。
- 同一 dataset/arcset 的外部写操作不由 job 管理器互斥；WebUI 只保证自身一次只跑一个 job。

## 8. 安全与限制

- MVP 不新增认证；WebUI 默认只监听 `127.0.0.1`。部署到共享环境时，必须由反向代理加认证，并限制可访问的用户。
- 不接受任意命令或任意参数；只接受预定义 job 类型和字段。
- `root_dir`、`shard_root`、`arcset.target_root` 是服务端路径，不是浏览器上传路径；需要对调用方做权限控制。
- 不在本设计中实现路径白名单；如果部署在多用户环境，应增加 `--allow-root` 或等价配置。
- 日志可能包含服务器路径和文件名；日志接口按 job 权限保护。
- CLI 子进程的取消是尽力而为；不保证在任意时刻立即终止。

## 9. WebUI 交互

最小交互：

- 在 Datasets 或 Dashboard 增加 “New Pipeline” 按钮。
- 表单字段按 §4.1 分组：Dataset、Arcset、Options。
- 提交后打开 job 抽屉，轮询 `GET /api/jobs/{id}` 和日志接口。
- 展示步骤时间线、当前步骤、成功/失败状态、错误摘要、取消按钮。
- 完成后提供 dataset 和 arcset 的跳转链接。
- 失败时展示失败步骤和最后 N 行日志，不自动重试。

不新增独立页面，不改变现有 Datasets/Arcsets 的查询页面。

## 10. 与生产 scalebox 的边界

本设计是单机演示/验收路径，不是生产调度器：

- WebUI 内 job 不持久化、不并行、不跨节点。
- scalebox 负责并行 shard pack、EC 批次、worker 调度、重试、断点、权限和审计。
- CLI 的数据面/元数据面契约保持不变；生产 worker 直接调用 CLI 或等价内部能力。
- WebUI job 的 REST 形态可以作为 UI 演示，但不承诺成为生产 API；生产接口以 scalebox 流水线为准。

## 11. 实现顺序（已完成）

1. `cmd/webui/job`：Job/Step 类型、Manager、单 job 互斥、日志缓冲、取消。
2. `cmd/webui/handler/job.go`：`POST/GET/list/logs/cancel` 路由与参数校验。
3. `cmd/webui/pipeline`：步骤编排、internal 调用、CLI Runner。
4. 前端：New Pipeline 表单、job 抽屉、轮询和日志。
5. `build/webui/Dockerfile`：加入同版本 `packfs` 二进制；compose 增加 `PACKFS_WEBUI_JOB_DIR` 并挂载。
6. 测试：job 状态机、409、取消、失败步骤、dataset-only、full EC 全流程。
7. 文档：更新 `cmd/webui/README.md`、`docs/design/api-webui.md` 的职责边界。

## 12. 已定与待确认

已定：

- `dataset.verify` 使用 `shard verify --json`；`verify_checksum=true` 时追加 `--checksum`，与 CLI 和生产验收路径一致。
- `stripe.validate` 通过后执行 `arcset.complete`，再按 `export=true` 决定是否导出。
- `arcset.export` 默认不执行；只有请求 `export=true` 时才生成 `arcset.json`。
- job 结束后保留 `<job-dir>`，方便排查。
- 不新增 PostgreSQL job 表；job 状态只存在 WebUI 进程内存。

待确认：

- 是否需要为 `POST /api/jobs` 增加认证或路径白名单；MVP 依赖 loopback 和反向代理。
- 是否需要在后续版本增加 job 持久化或失败续跑；当前明确不做。
- 是否需要把 `shard verify` 换成 `fsck.CheckDataset` 以覆盖 segment 级检查；当前不做。
