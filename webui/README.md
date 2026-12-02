# packfs WebUI

元数据控制台，编译时通过根目录 `embed.go` 的 `//go:embed all:webui` 嵌入 `packfs` 二进制。

> 状态（2026-12）：已切换到新 API。WebUI 只做元数据导入、只读查询和有限本地校验；`shard pack/unpack/ec/pad/recover/copy`、FUSE 挂载/卸载仍由 CLI/worker 执行，界面只提供可复制命令。

## 启动

```sh
PACKFS_PG_URL='postgres://...' packfs serve --addr=:8080 --db-dir=/data/packfs/datasets
# 浏览器打开 http://localhost:8080
```

- Datasets 页签读取 `--db-dir` 下的独立 SQLite。
- Arcsets / Shards 页签使用 PostgreSQL；未配置 PG 时 arcset 功能返回 503。
- Filesystem 页签展示本机 OS 挂载表中的 packfs 挂载，并执行只读 fsck。
- 管道末端为“移交下游存储”，不展示介质/磁带状态。

## 页面

- **Dashboard**：dataset/arcset 数量、DATA/EC shard 统计、待处理元数据状态。
- **Datasets**：创建计划；dataset 详情含 Files、Shards、副本和 CLI 命令；支持 import-shard、add-replica、mark-built。
- **Arcsets**：创建、append、import-data/import-shard/import-ec/import-recovered、副本、validate、expand、export；EC 布局只读展示。
- **Shards**：按 dataset UID 或 arcset ID 查询逻辑 shard、状态和副本。
- **Filesystem**：挂载列表和 fsck；挂载/卸载只展示 CLI 命令。

页面风格和紧凑表格样式参考 `go-scalebox/cmd/webui`。

## 文件

- `index.html`：页面骨架、侧栏、图标。
- `js/app.js`：REST API 客户端、页面渲染、抽屉/表单。
- `css/style.css`：布局、卡片、紧凑表格、抽屉和响应式样式。

API 路由与端点说明见 `docs/design/api-webui.md`。
