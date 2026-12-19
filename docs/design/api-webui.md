# API / WebUI

> 状态（2026-12）：WebUI 已拆为独立二进制 `packfs-webui`，不再是 `packfs` CLI 的子命令。旧端点、`internal/makeec`、`recoverec.Run` 已删除。API 支持元数据写入、只读查询、有限本地校验，以及单机串行 `/api/jobs`；数据面步骤由 job 内的 `packfs` CLI 执行。生产并行/分布式编排由 scalebox 负责。命令语义见 [commands-db.md](commands-db.md)，job 设计见 [webui-workflow.md](webui-workflow.md)。

## 0. 启动与部署

```sh
go build -o packfs-webui ./cmd/webui
PACKFS_PG_URL='postgres://...' ./packfs-webui \
  --addr=127.0.0.1:8080 --db-dir=/data/packfs/datasets \
  --job-dir=/data/packfs/jobs --packfs-bin=packfs
```

- `--addr` 缺省为 `$PACKFS_WEBUI_ADDR`，未设置时 `127.0.0.1:8080`。
- `--db-dir` 缺省为 `$PACKFS_DATASET_DB_DIR` 或 `~/data/packfs/datasets`。
- `--job-dir` 缺省为 `$PACKFS_WEBUI_JOB_DIR`、`$PACKFS_STORE_ROOT/jobs`，最后回退到 `<db-dir>/../jobs`。
- `--packfs-bin` 缺省为 `$PACKFS_BIN` 或 `packfs`。
- Docker 镜像与 compose 见 `build/webui/`、`build/compose.yaml`；镜像同时包含 `packfs` 和 `packfs-webui`。容器内外必须用相同绝对路径挂载 dataset/shard/job 目录。
- 容器内的 `/api/fs/mounts` 只反映容器挂载命名空间，不反映宿主机 FUSE 挂载。

### 架构

```text
浏览器 ── HTTP ──> packfs-webui
                    ├─ /api/*  → REST handler (cmd/webui/handler/)
                    └─ /*      → 内嵌静态文件 (//go:embed all:frontend)
```

## 1. 职责边界

- **API 负责**：dataset/arcset 元数据导入、副本登记、mark-built、validate、complete、export，只读列表/详情/布局/fsck，以及预定义的串行 workflow job。
- **API 不负责**：FUSE 挂载/卸载、并行/分布式调度、失败续跑。job 的数据面步骤调用 `packfs` CLI，但只接受预定义 job 类型，不提供任意命令代理。
- `mark-built`、`validate`、`fsck` 和 job 数据面步骤会读取本地 shard 文件；`packfs-webui` 必须能访问这些路径，否则返回错误。
- WebUI 配置 PG 时，`POST /api/datasets`、`import-shard`、`mark-built` 以及 pipeline 的对应步骤会同步 `t_dataset_ref` / `t_dataset_shard_summary` 摘要；未配置 PG 时仍只操作本地 SQLite。历史 dataset 用 CLI `dataset register` / `dataset sync` 补登记。
- 导入、append、validate 等重复调用不产生重复行；`POST /api/datasets` 和 `POST /api/arcsets` 是创建操作，不是幂等。
- WebUI 与 CLI 共用 `datasetops` / `arcsetops` / placement / EC / validate / complete / export 逻辑；WebUI 只调用控制面操作，`shard pack` / `stripe ec` / `shard copy` 等数据面命令由 job/worker 执行，挂载/卸载仍由 CLI 触发。

## 2. 约定

- `packfs-webui` 只持有一个 `--db-dir`；dataset 一律用 UID 定位，请求不接受客户端 `dataset_db` / `db_dir`。
- `metadata_dir`、`root_dir`、`job-dir` 是服务端本地路径，不做浏览器上传。
- 列表分页：文件、shard、segment 和 arcset shard 列表在传 `limit`/`offset` 时返回 `{items,total,limit,offset}`，`limit` 缺省 200、最大 1000；文件/shard 列表在完全不传分页与过滤参数时兼容返回数组，segment 与带过滤参数的查询始终返回分页结构。`/api/datasets`、`/api/arcsets` 顶层摘要列表始终返回数组。
- 响应：`{ok:true,data}` / `{ok:false,code,error}`；PG 未配置返回 503 + `PG_UNAVAILABLE`。
- 元数据端点仍是同步调用；workflow 通过 `/api/jobs` 异步执行，单进程一次只允许一个 job。
- job 状态只保存在内存，WebUI 重启后丢失；不提供持久化、队列、自动重试或断点续跑。

## 3. API

### 系统与只读

| 方法 | 路由 | 说明 |
|------|------|------|
| GET | `/api/health` | 进程、PG、dataset 目录 |
| GET | `/api/datasets` | dataset 摘要列表 |
| GET | `/api/datasets/{uid}` | dataset 详情 |
| GET | `/api/datasets/{uid}/files?limit&offset` | 分页文件清单 |
| GET | `/api/datasets/{uid}/shards?state&limit&offset` | 分页 shard + segment/replica 计数 |
| GET | `/api/datasets/{uid}/shards/{seq}` | 单 shard + 副本 |
| GET | `/api/datasets/{uid}/shards/{seq}/segments?limit&offset` | 分页 segment |
| GET | `/api/arcsets` | arcset 列表 |
| GET | `/api/arcsets/{id}` | arcset 详情 + relation |
| GET | `/api/arcsets/{id}/datasets` | relation 列表 |
| GET | `/api/arcsets/{id}/shards?type&group&stripe_seq&pos&limit&offset` | 分页 + 过滤 |
| GET | `/api/arcsets/{id}/shards/{shardID}` | 单 shard + 副本 |
| GET | `/api/arcsets/{id}/plan` | 只读条带布局 |
| GET | `/api/fs/mounts` | 本机 packfs 挂载 |
| POST | `/api/fs/fsck` | 只读完整性检查 |

### workflow job

| 方法 | 路由 | 说明 |
|------|------|------|
| POST | `/api/jobs` | 创建并启动 `dataset_pipeline` / `full_pipeline`，返回 `202` |
| GET | `/api/jobs` | 列出当前进程内的 job |
| GET | `/api/jobs/{id}` | job 状态和步骤 |
| GET | `/api/jobs/{id}/logs?offset=N` | 增量读取 job 日志 |
| POST | `/api/jobs/{id}/cancel` | 请求取消当前 job |

`POST /api/jobs` 只接受预定义字段；不接收任意 CLI 参数。单进程有 active job 时返回 `409 JOB_BUSY`；未注入 pipeline runner 时返回 `503 JOB_UNAVAILABLE`；`full_pipeline` 未配置 PG 时返回 `503 PG_UNAVAILABLE`。

### dataset 元数据面

| 方法 | 路由 | 说明 |
|------|------|------|
| POST | `/api/datasets` | 创建计划；接受 `shard_root` / `plan_file` |
| POST | `/api/datasets/{uid}/import-shard` | 导入 `shards.tsv` / `replicas.tsv` |
| POST | `/api/datasets/{uid}/add-replica` | 构建期副本登记 |
| DELETE | `/api/datasets/{uid}/shards/{seq}/replicas/{replicaID}` | 删除单个副本记录 |
| POST | `/api/datasets/{uid}/mark-built` | 校验并冻结 dataset |

### arcset 元数据面

> 端点使用 `import-parity` / `import-recovered`；`import-shard` 只保留在 dataset 元数据面。

| 方法 | 路由 | 说明 |
|------|------|------|
| POST | `/api/arcsets` | 创建 arcset |
| POST | `/api/arcsets/{id}/append` | 注册 dataset，不冻结 |
| POST | `/api/arcsets/{id}/import-data-shard` | 登记一个 DATA shard 的 placement；请求体 `{dataset_uid, dataset_seq}`，均必填 |
| POST | `/api/arcsets/{id}/import-parity` | 导入 EC/PAD 元数据 |
| POST | `/api/arcsets/{id}/import-recovered` | 导入 `stripe recover` 的 DATA 元数据 |
| POST | `/api/arcsets/{id}/add-replica` | 交接后临时/额外副本登记（规范默认路径不写入） |
| DELETE | `/api/arcsets/{id}/shards/{shardID}/replicas/{replicaID}` | 删除单个副本记录 |
| GET | `/api/arcsets/{id}/stripes` | 列出 stripe、计数和派生状态；支持 `group` / `state` / 分页 |
| GET | `/api/arcsets/{id}/stripes/{group}/{seq}` | 展示一个 stripe 的完整位置布局 |
| POST | `/api/arcsets/{id}/validate` | `stripe validate`：校验一个 stripe 的 DATA；请求体 `{group, stripe_seq}`；不更新 health/status |
| POST | `/api/arcsets/{id}/complete` | 检查布局完整性并置 `completed`；不读 shard、不改 health |
| POST | `/api/arcsets/{id}/expand` | 增加 partition group |
| POST | `/api/arcsets/{id}/export` | 生成 manifest；要求 `status=completed` |

## 4. WebUI

页面：Dashboard、Datasets、Arcsets、Shards、Filesystem。

- Datasets 页签：创建计划；`New Pipeline` 提交 `dataset_pipeline` 或 `full_pipeline` job。提交后打开 job 抽屉，显示步骤时间线、状态、日志、取消和 dataset/arcset 跳转。
- Dataset 详情抽屉：Overview / Files / Shards；支持 import-shard、add-replica、mark-built；每个 shard 展示 pack/unpack CLI 命令。
- Arcset 详情抽屉：Overview / Datasets / Shards / EC Layout；支持 append、import-data-shard、import-parity、import-recovered、副本、stripe list/show、validate、complete、expand、export。
- EC Layout 只读展示 DATA/EC/PAD；编码与恢复命令由用户复制到 CLI。
- Filesystem 展示挂载列表和 fsck；挂载/卸载只展示 CLI 命令。挂载列表是 `packfs-webui` 进程所在环境的本地视图；容器内只显示容器命名空间，宿主 FUSE 挂载需在宿主机用 CLI 查看。
- 不展示介质/磁带状态；job 日志只反映当前进程内的执行。
- 页面风格和紧凑表格参考 `go-scalebox/cmd/webui`。

### 前端实现

- 纯 HTML/CSS/JS，无前端框架，静态资源通过 `//go:embed all:frontend` 嵌入 `packfs-webui`。
- 页面顶部展示工作流管道：源目录 → Dataset → Shard → Arcset → EC → 移交下游存储。
- EC Layout 用 DATA/EC/PAD 方块展示条带布局与丢失/恢复状态；编码和恢复仍由用户复制 CLI 命令执行。
- 每个操作旁提供对应 `packfs` 命令栏，可一键复制；界面只展示，不直接执行任意命令。
- Filesystem 页签展示当前进程可见的挂载列表和 fsck 结果，不提供挂载/卸载按钮。

## 5. 尚未实现

- dataset / arcset 删除端点（级联范围待定）。
- 单 shard 校验 / 单 shard 解包 API。
- FUSE 挂载/卸载 API；挂载仍用 CLI。
- job 持久化、跨进程队列、并行/分布式执行、重启恢复。
- dataset FUSE 挂载的同一定位模型：构建期 SQLite 副本；定稿后规范路径（全局文件优先，对象存储其次），已注册 arcset 时回退 arcset 布局/PG 临时副本。
