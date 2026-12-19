# 打包与格式

> 2026-12 起，dataset 输出目录、分组计划与分布式打包接口按 [shard-location.md](shard-location.md) 和 [commands-db.md](commands-db.md) 的目标模型执行。
> 本文只描述打包格式、分组、并行与分布式约定。

## 1. 压缩取值校验

- `dataset create` / `shard pack` 只接受 `""`、`zstd`、`xz`、`segment:zstd`、`segment:xz`。
- 其他值（含 `zstd_seekable`）直接报错。
- FUSE 随机读优先 `segment:*`；shard 级压缩可挂载，但每次读取全量解压。

## 2. dataset 输出目录

- dataset SQLite 默认当前目录的 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时，`dataset create` 使用 `$STORE_ROOT/datasets/<dataset_key>/dataset.db`。`--dataset-db` 覆盖。
- DATA shard 默认输出 `<dataset_dir>/shard/`；`--shard-root` 覆盖。
- `dataset create` 只扫描并写计划，不生成 shard 文件。
- `shard pack` 按 `--dataset-seq` 生成单个 shard；输出 shard 文件和 `--metadata-out` 元数据。
- `dataset import-shard` 把 packed 状态和副本写回 dataset SQLite。
- 固定目录模式：`$STORE_ROOT/datasets/<dataset_key>/{dataset.db,shard/,logs/,tmp/}`；`dataset create` 已支持该默认路径，`dataset list` / WebUI / `fs mount --source-root` 已能发现；显式 `--dataset-db`/`--shard-root` 优先。

## 3. 分组计划

不再生成旧 shard 分组 `.def` 文件。分组结果直接落在 `t_shard` + `t_segment`：

- `dataset create` 扫描 `t_file`，按内置规则或 `--plan-file` 的外部计划写 `t_shard(state=planned)` + `t_segment`。
- dataset 内逻辑顺序由 `t_shard.seq` 决定：默认按扫描/分组顺序，传 `--plan-file` 时按 plan.tsv 行顺序。平台不再做运行时排序。
- 自定义分组和命名（如 astro 的 channel/time）由应用脚本生成 `plan.tsv`，`dataset create --plan-file` 导入；平台不解析时间、channel 或扩展名。详见 [app-shard-naming.md](app-shard-naming.md)。
- `shard pack` 只读 `t_shard` + `t_segment`，不再读 `.def`。

## 4. 并行打包

- 数据面：多个 `shard pack --dataset-seq=N` 可以并行；每个命令只写自己的 shard 文件和元数据，不写库。
- 元数据面：`dataset import-shard` 串行写 dataset SQLite；按 `(dataset, dataset_seq)` 幂等 upsert。
- 输出顺序与串行一致：按 `dataset_seq` 命名，不依赖完成顺序。
- 补 10 万文件场景的 benchmark。

## 5. ISO

- ISO 格式保留在 packfs 仓库中，后续可能不常用但不删除。
- 不做特殊处理（包括固定时间戳 / 可复现构建）；有实际需求再议。

## 6. 分布式打包

- packfs CLI 保持单机执行；分布式由外部调度器（如 scalebox）调度。
- 数据面 worker 执行：`shard pack`、`stripe pad`、`stripe ec`、`stripe recover`、`shard copy`。
- 控制面由 router 串行执行：`dataset import-shard`、`dataset mark-built`、`arcset append`、`arcset import-data-shard`、`arcset import-recovered`、`arcset import-parity`、`arcset complete`、`arcset export`。
- **控制面串行**：同一 stripe 的元数据写操作由 router 串行调用；不同 stripe 可以并行。packfs 不内置 arcset 锁。
- **数据面并行**：dataset shard 打包、stripe EC 编码、副本复制可以并行；同一 shard/stripe 必须幂等。
- **路径可见性**：`--dataset-db` 和 `--arcset-id` 必须对执行节点可见；共享存储或本地副本由外部调度器负责。
- **EC 流式**：大 shard 的编码/恢复/校验使用 [ec-streaming.md](ec-streaming.md) 的分块 API。
- 不把 scalebox 依赖引入 packfs 核心包。
- object URI、离线介质和无共享挂载的远程节点：数据迁移/映射由下游执行，packfs 只提供 `shard path` 和临时副本元数据；离线副本类型已移除。

## 7. PAD shard 与命名（仅 m>0）

`m=0` 时不存在 EC/PAD，最后一条带可不足 k，不补 PAD。

- dataset 阶段：DATA shard 默认使用标准序号（如 `0000.tar`），不带分区前缀；应用可通过 `dataset create --plan-file` 自定义 shard 名和 segment 组成。
- arcset 阶段：partition 目录（默认 2 位、最大 3 位）+ 文件名 seq 前缀：`<partition>/<seq>D-<dataset_key>-<原名>`、`<partition>/<seq>E.<ext>`、`<partition>/<seq>P.<ext>`。`seq` 固定宽度，默认 3，最大 5。
- PAD 由 `stripe pad` 生成 0 字节文件；`arcset import-parity` 登记元数据。
- PAD 只占条带位置，不消耗 `used_capacity`；新增 dataset 时优先复用 PAD 位置，并重算受影响 stripe 的 EC。
- recover 时 PAD 缺失按全零处理，可直接重新生成空文件。
- 下游存储系统必须接受 PAD 类型并把空文件写入对应分区。

## 待决问题

1. 分组的 CLI 参数和导入格式。
2. 并行的默认线程数与 SQLite 写锁策略。
3. ISO 固定时间戳的时间基准。
4. 数据面命令是否需要 `--task-file` 以支持无 DB 权限节点。
