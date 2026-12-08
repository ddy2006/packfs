# packfs WebUI

元数据控制台 + 单机串行 workflow job。独立二进制 `packfs-webui`；前端通过 `cmd/webui/embed.go` 的 `//go:embed all:frontend` 编译进二进制。WebUI 进程本身不依赖 CLI，但 job 的数据面步骤会调用同版本 `packfs` CLI。

> 状态（2026-12）：已切换到新 API。WebUI 支持元数据导入、只读查询、有限本地校验，以及 `dataset_pipeline` / `full_pipeline` 串行 job。数据面步骤由 job 内的 `packfs` CLI 执行；生产环境的并行打包、分布式 worker、重试和持久化由 scalebox 流水线负责。
>
> 完整示例：`examples/astro/WEBUI.md`（在 WebUI 中跑通 dataset + arcset + EC + export）。

## 启动

```sh
go build -o packfs-webui ./cmd/webui

PACKFS_PG_URL='postgres://...' ./packfs-webui \
  --addr=127.0.0.1:8080 --db-dir=/data/packfs/datasets \
  --job-dir=/data/packfs/jobs --packfs-bin=packfs
# 浏览器打开 http://localhost:8080
```

- `--addr` 缺省为 `$PACKFS_WEBUI_ADDR`，未设置时 `127.0.0.1:8080`。
- `--db-dir` 缺省为 `$PACKFS_DATASET_DB_DIR` 或 `~/data/packfs/datasets`；可包含扁平 `<uid>.db` 或固定目录 `<dataset_key>/dataset.db`。
- `--job-dir` 缺省为 `$PACKFS_WEBUI_JOB_DIR`、`$PACKFS_STORE_ROOT/jobs`，最后回退到 `<db-dir>/../jobs`。
- `--packfs-bin` 缺省为 `$PACKFS_BIN` 或 `packfs`。
- 已有 PostgreSQL 数据库升级时，先执行 `packfs db migrate`；WebUI 启动时不会自动迁移。
- Datasets 页签读取 `--db-dir` 下的独立 SQLite；`New Pipeline` 创建内存 job。未指定 `shard_root` 时每个 dataset 使用 `<db-dir>/<uid>/shard`，避免多个 dataset 共用 shard 文件名。
- `New Dataset` / `New Pipeline` 可选 `plan_file`（WebUI 本机绝对路径）；填写后由 `dataset create --plan-file` 应用应用侧计划，不填写保持默认序号命名。
- `New Pipeline` 当前写扁平 `<db-dir>/<uid>.db`；WebUI 可发现固定目录，但建流程尚未切到固定目录。
- Arcsets / Shards 页签使用 PostgreSQL；`full_pipeline` 需要 PG，未配置时返回 503。
- Filesystem 页签展示当前进程所在环境的 OS 挂载表中的 packfs 挂载，并执行只读 fsck；容器内只能看到容器命名空间。
- 管道末端为“移交下游存储”，不展示介质/磁带状态。

## 容器

```sh
docker compose -f build/compose.yaml up -d --build
curl http://127.0.0.1:8080/api/health
```

compose 默认把宿主 `${PACKFS_STORE_ROOT:-/data/packfs}` 以相同绝对路径挂入容器。dataset 的 `shard_root` 是绝对路径，容器内外路径必须一致，否则 `mark-built`、`validate`、`fsck` 会找不到 shard。

WebUI 镜像同时包含 `packfs` 和 `packfs-webui`；job 使用 `PACKFS_WEBUI_JOB_DIR` 保存每个 job 的 metadata 目录，数据面步骤调用 `/usr/local/bin/packfs`。更完整的说明见 `build/README.md`。

## 页面

- **Dashboard**：dataset/arcset 数量、DATA/EC shard 统计、待处理元数据状态。
- **Datasets**：创建计划；`New Pipeline` 启动串行 job；dataset 详情含 Files、Shards、副本和 CLI 命令；支持 import-shard、add-replica、mark-built。
- **Job 抽屉**：显示步骤时间线、状态、日志、取消、dataset/arcset 跳转；job 只保存在内存。
- **Arcsets**：创建、append、逐 shard import-data-shard/import-parity/import-recovered、副本、stripe list/show、validate、complete、expand、export；EC 布局只读展示。
- **Shards**：按 dataset UID 或 arcset ID 查询逻辑 shard、状态和副本。
- **Filesystem**：挂载列表和 fsck；挂载/卸载只展示 CLI 命令。

页面风格和紧凑表格样式参考 `go-scalebox/cmd/webui`。

## 文件

- `main.go`：进程入口、参数、PG 连接、job runner、HTTP server、优雅退出。
- `router/router.go`：API 路由 + 静态前端。
- `handler/`：REST API（dataset SQLite + PG + `/api/jobs`）。
- `job/`：内存 job 状态、单 active job、日志缓冲和取消。
- `pipeline/`：串行步骤编排，元数据走 `internal`，数据面走 `packfs` CLI。
- `embed.go`：嵌入 `frontend/`。
- `frontend/index.html`：页面骨架、侧栏、图标。
- `frontend/js/app.js`：REST API 客户端、页面渲染、job 抽屉/表单。
- `frontend/css/style.css`：布局、卡片、紧凑表格、抽屉和响应式样式。

API 路由与端点说明见 `docs/design/api-webui.md`；job 设计见 `docs/design/webui-workflow.md`。
