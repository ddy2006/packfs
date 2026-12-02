# packfs WebUI

元数据控制台，独立二进制 `packfs-webui`，不依赖 `packfs` CLI 进程。前端通过 `cmd/webui/embed.go` 的 `//go:embed all:frontend` 编译进二进制。

> 状态（2026-12）：已切换到新 API。WebUI 只做元数据导入、只读查询和有限本地校验；`shard pack/unpack/ec/pad/recover/copy`、FUSE 挂载/卸载仍由 CLI/worker 执行，界面只提供可复制命令。

## 启动

```sh
go build -o packfs-webui ./cmd/webui

PACKFS_PG_URL='postgres://...' ./packfs-webui \
  --addr=127.0.0.1:8080 --db-dir=/data/packfs/datasets
# 浏览器打开 http://localhost:8080
```

- `--addr` 缺省为 `$PACKFS_WEBUI_ADDR`，未设置时 `127.0.0.1:8080`。
- `--db-dir` 缺省为 `$PACKFS_DATASET_DB_DIR` 或 `~/data/packfs/datasets`。
- Datasets 页签读取 `--db-dir` 下的独立 SQLite。
- Arcsets / Shards 页签使用 PostgreSQL；未配置 PG 时 arcset 功能返回 503。
- Filesystem 页签展示当前进程所在环境的 OS 挂载表中的 packfs 挂载，并执行只读 fsck；容器内只能看到容器命名空间。
- 管道末端为“移交下游存储”，不展示介质/磁带状态。

## 容器

```sh
docker compose -f build/compose.yaml up -d --build
curl http://127.0.0.1:8080/api/health
```

compose 默认把宿主 `${PACKFS_STORE_ROOT:-/data/packfs}` 以相同绝对路径挂入容器。dataset 的 `shard_root` 是绝对路径，容器内外路径必须一致，否则 `mark-built`、`validate`、`fsck` 会找不到 shard。更完整的说明见 `build/README.md`。

## 页面

- **Dashboard**：dataset/arcset 数量、DATA/EC shard 统计、待处理元数据状态。
- **Datasets**：创建计划；dataset 详情含 Files、Shards、副本和 CLI 命令；支持 import-shard、add-replica、mark-built。
- **Arcsets**：创建、append、import-data/import-shard/import-ec/import-recovered、副本、validate、expand、export；EC 布局只读展示。
- **Shards**：按 dataset UID 或 arcset ID 查询逻辑 shard、状态和副本。
- **Filesystem**：挂载列表和 fsck；挂载/卸载只展示 CLI 命令。

页面风格和紧凑表格样式参考 `go-scalebox/cmd/webui`。

## 文件

- `main.go`：进程入口、参数、PG 连接、HTTP server、优雅退出。
- `router/router.go`：API 路由 + 静态前端。
- `handler/`：REST API（dataset SQLite + PG）。
- `embed.go`：嵌入 `frontend/`。
- `frontend/index.html`：页面骨架、侧栏、图标。
- `frontend/js/app.js`：REST API 客户端、页面渲染、抽屉/表单。
- `frontend/css/style.css`：布局、卡片、紧凑表格、抽屉和响应式样式。

API 路由与端点说明见 `docs/design/api-webui.md`。
