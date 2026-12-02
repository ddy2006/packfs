# packfs WebUI

管理面板前端，编译时通过根目录 `embed.go` 的 `//go:embed all:webui` 嵌入 `packfs` 二进制。

> 状态：WebUI 仍为 legacy，对应旧 API；迁移到 `import-shard`/`import-data`/`import-ec` 前不按新设计验收。目标命令见 `docs/design/commands-db.md`，端点差异见 `docs/design/api-webui.md`。

## 启动

```sh
PACKFS_PG_URL='postgres://...' packfs serve --addr=:8080 --db-dir=/data/packfs/datasets
# 浏览器打开 http://localhost:8080
```

- dataset 页签读取 `--db-dir` 下的独立 SQLite。
- arcset / EC / shard 布局页签使用 PostgreSQL；未配置 PG 时这些页签返回 503。
- 文件系统页签展示本机 OS 挂载表中的 packfs 挂载，并执行只读 fsck；挂载/卸载仍用 CLI。
- 管道末端为“移交下游存储”，不展示介质/磁带状态。

## 文件

- `index.html`：页面骨架、页签、表单。
- `js/app.js`：REST API 客户端与渲染逻辑。
- `css/style.css`：样式。

API 路由与端点说明见 `docs/design/api-webui.md`。
