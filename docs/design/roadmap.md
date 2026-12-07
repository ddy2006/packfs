# packfs 路线图

> 2026-12-07。只记录当前已确认的缺口、优先级和下一步，不展开新设计。
> 关联：[README.md](README.md)、[shard-location.md](shard-location.md)、[fuse.md](fuse.md)、[../data-plane/benchmark.md](../data-plane/benchmark.md)。

## 1. 功能缺口

| 优先级 | 缺口 | 现状 | 下一步 |
|---|---|---|---|
| P0 | 固定目录模型 | `dataset create` / `arcset create` 已支持 `PACKFS_STORE_ROOT`/`--store-root` 默认路径；`dataset list`、WebUI、`fs mount --source-root` 已识别固定目录；`node_root` 仍待补 | 暂不展开多节点，先处理 locator |
| P0 | dataset 作用域定位 | `shard path`、`shard copy`、`shard verify`、`shard unpack --dataset-seq`、FUSE dataset 挂载和 `fsck --dataset-db` 已接入本地/SQLite 副本和可选 PG 回退；全量 `shard unpack` 仍只读 `shard_root` | 全量 unpack 按需再补，暂不改 |
| P1 | PG schema 版本化与测试 | `schema_migrations` + 嵌入式迁移 + `packfs db migrate` 已实现；v1 应用/幂等测试已补；仍缺迁移断点/故障注入和 CI | 上生产前补故障测试；当前不阻塞功能验证 |
| P1 | 下游交接契约 | manifest 注册方式、多 group 分区编号、原文件名字符集、恢复取回目录与目标仍待定 | 与下游确认后更新 `downstream-handoff.md` |
| P2 | WebUI 缺口 | 缺 dataset/arcset 删除、单 shard 校验/解包 API、FUSE 挂载 API、job 持久化；写操作无进程内串行化 | 按实际使用需求逐项补 |
| P2 | WebUI 体验 `examples/astro` | `full_pipeline` 已实测跑通 astro（1920 文件、48 DATA、12 stripe、72 shard）；文档见 `examples/astro/WEBUI.md` | 保持 UI 字段与文档同步；recover/unpack 仍用 CLI |
| P2 | 其他 | 命令自动补全、`--task-file`、自定义 shard 文件名 | 有明确调用方再做 |

## 2. 执行顺序

1. **固定目录最小闭环**：`PACKFS_STORE_ROOT`、`dataset_key`、`arcset_key`、`default_root`；显式路径保持可覆盖。create 默认路径已完成；暂不做 `node_root` 多节点和通用配置框架。
2. **发现链路**：`dataset list`、WebUI、`fs mount --source-root` 识别 `<dataset_key>/dataset.db`；已完成，compose 继续使用 `$STORE_ROOT/datasets`。
3. **dataset locator**：`copy` / `verify` / `unpack --dataset-seq` 和 FUSE/fsck 已接入副本/PG 回退；全量 `shard unpack` 保持现状。
4. **PG 迁移与交接契约**：PG 版本化已完成；交接契约按下游确认推进。

每一步独立验证；没有实际阻塞的项不提前实现。

## 3. 性能待办

- 当前不继续 EC 调优：EC gen 已完成 P1a，P1b 暂不触发；recover 已停止调优。
- 先做 P2.2 基线：pack-large、pack-small、copy-single、copy-multi、unpack、preload。
- 先测单文件单流，记录 wall、CPU、RSS、`rchar/wchar`、`read_bytes/write_bytes` 和磁盘带宽；确认单文件 SHA 是否限制吞吐。
- 只有基线显示明确瓶颈且改动有 ≥10% 收益，才改代码；不先引入并行 pack/copy 抽象。
- 详见 [../data-plane/benchmark.md](../data-plane/benchmark.md) §4。

## 4. 明确不做

- `zstd_seekable`、ISO 可复现构建。
- network-io、JBOD/NVMe profile、多实例调度。
- 100GB 全量基准和未测硬件的默认参数。
- 为未确认的下游流程提前增加 API 或通用框架。
