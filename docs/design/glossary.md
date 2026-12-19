# 术语表

> packfs 只使用“分区 / 分区组 / 条带”等逻辑术语，不直接提磁带、磁带组、机械手等下游概念；下表的“下游对应”仅用于对齐，不进入 packfs 代码与正式接口。

| 术语 | 定义 | 下游对应 |
|------|------|----------|
| **arcset** | 归档集，包含 `group_count` 个分区组；`group_count` 可显式扩容；只直接引用 stripe | 一个 arcset 对应多组 k+m 盘介质 |
| **partition group（分区组）** | k+m 个 partition 组成的一组，构成一个完整的 EC 空间；逻辑数据容量 = `k × stripes_per_group × shard_max_bytes` | 一组 k+m 盘磁带 |
| **group_no** | 分区组序号，0-based；`group_no = 0..group_count-1` | — |
| **partition（分区）** | 一份逻辑介质，每个条带在其中放一个 shard；目录位数由 `partition_width` 决定，默认 2 位，最大 3 位；容量 = `partition_capacity` | 一盘磁带/一份介质 |
| **partition_count** | 分区总数 = `group_count × (k+m)` | 介质总数 |
| **stripe（条带）** | 分区组内同一行的 k+m 个位置：k 个 DATA + m 个 EC；PAD 用于补齐缺失的数据位置。`m=0` 时只有 k 个 DATA，最后一条带可不足 k。PG 一等对象 `t_stripe`，拥有该条带的全部 shard | 同一行分布在 k+m 盘上的 shard |
| **无 EC（m=0）** | arcset 不启用纠删码：`--ec=k`；无 EC/PAD，`validate` 只做数据校验 | 纯数据分区组 |
| **PAD 替换 / 条带重算** | 目标逻辑槽位已有 PAD 时替换为 DATA，并对该条带整体重新计算 EC | — |
| **position / pos** | 条带内位置：0..k-1 为数据位置，k..k+m-1 为校验位置 | — |
| **seq** | 分区组内的条带序号，0-based；按 `seq_width` 固定宽度零填充，默认 3 位；超范围报错 | — |
| **seq_width** | arcset 参数：文件名中 `seq` 的零填充位数，默认 3，允许 1..5；创建后不可修改 | — |
| **partition_width** | arcset 参数：partition 目录数字位数，默认 2，最大 3；创建后不可修改 | — |
| **layout** | 分区布局：`raid3`（数据/校验位置固定，默认）或 `raid5`（每 stripe 校验块旋转 1 位）；创建后不可修改 | 固定/轮转分布 |
| **shard** | 一个 shard 文件；dataset 层只有 DATA，arcset 层有 DATA / EC / PAD；恰好属于一个 stripe | — |
| **DATA / EC / PAD** | shard 类型：数据、校验、0 字节填充；`m=0` 时只有 DATA | — |
| **dataset** | 不可变文件集合，生成不带分区前缀的数据 shard | — |
| **dataset SQLite** | 每个 dataset 一个独立 SQLite 文件，默认当前目录 `./dataset.db`；保存 dataset/file/segment/DATA shard/副本 | — |
| **PostgreSQL 全局库** | 全局摘要与 arcset 权威库：`t_dataset_ref`（dataset 摘要）、`t_dataset_shard_summary`（dataset 级 shard 摘要）、`t_arcset`、`r_arcset_dataset_ref`、`t_stripe`、`t_shard`（DATA/EC/PAD）、`t_shard_replica`；`t_fs_mount` 已废弃 | — |
| **dataset_uid** | dataset 的全局标识，本地生成 UUID；写入 dataset SQLite 和 PG 的 `t_dataset_ref` | — |
| **dataset status** | dataset SQLite 生命周期：`building` / `built`；`dataset create` 只写计划，`shard pack` + `dataset import-shard` 逐个 packed，`dataset mark-built` 置 `built` 并冻结；配置 PG 时同步到 `t_dataset_ref.status` | — |
| **t_dataset_shard_summary** | dataset 级 shard 摘要表（`dataset_ref`、`seq`、`logical_path`、`file_size`、`checksum`、`state`）；不是 arcset placement，EC/PAD 不进入此表 | — |
| **last_access_at** | dataset 级最近实际访问时间（PG `t_dataset_ref`）；由 `dataset touch-access`、unpack/copy、FUSE 读取单调更新 | — |
| **shard state（dataset）** | dataset `t_shard.state`：只有 `planned` / `packed`；`packing` / `failed` 不是持久状态 | — |
| **stripe state** | `t_stripe.ec_state`：`none` / `pending` / `ready` / `stale`；`open/full/ec_ready/stale` 由 shard 计数和 `ec_state` 派生 | — |
| **shard command** | 数据面 `shard` 命名空间：`pack` / `preload` / `unpack` / `copy` / `verify` / `path`；arcset 作用域的 `verify` 支持 stripe/pos 过滤 | — |
| **stripe command** | 数据面 `stripe` 命名空间：`list` / `show` / `pad` / `ec` / `validate` / `recover`；除 `list` 外一次一个 stripe | — |
| **logical_path** | shard 的规范相对路径：dataset 为 `<shard_name>`，arcset 为 `<partition>/<logical_name>` | — |
| **t_shard_replica** | shard 的物理副本：`kind`（global/node/object）、`node_ip`、`root`、`rel_path`、`state`、`priority`；dataset 构建期 SQLite 副本定稿清空，PG 仅作临时/额外副本并在 arcset complete 清空 | — |
| **frozen（冻结）** | dataset SQLite 在 `dataset mark-built` 后转为只读；`arcset append` 不触发冻结 | — |
| **file** | dataset 中的原始文件 | — |
| **segment** | file 在 shard 内的一个字节区间，记录 offset/size/csize | — |
| **dataset_key** | dataset 在 arcset 内的唯一短标识，用于数据 shard 文件名前缀；缺省 `ds<UID 去连字符后的前 8 位>`（如 `ds3f2a1c9b`），可显式指定；冲突直接报错 | — |
| **dataset_seq** | dataset 内 DATA shard 的逻辑序号，由 `t_shard.seq` 记录；默认按扫描/分组顺序，自定义时按 plan.tsv 行顺序 | — |
| **global_order** | arcset 全局逻辑序号 = 前面 dataset 的 `shard_count` 之和 + `dataset_seq`；placement 由它计算，与导入顺序无关 | — |
| **stripes_per_group** | 每个分区组的条带数 = `floor(partition_capacity / shard_max_bytes)`；`arcset create` 写入 metadata，placement 只读该值 | — |
| **shard_max_bytes** | DATA shard 大小上界；arcset 创建时必填，同一 arcset 下所有 dataset 必须一致 | — |
| **partition_capacity** | 单个 partition 的容量 | 单盘磁带容量 |
| **used_capacity** | partition 已写入 shard 的实际大小（压缩后），由 `SUM(t_shard.file_size)` join `t_stripe` 计算 | — |
| **available_capacity** | partition 剩余容量 = `partition_capacity - used_capacity`；随压缩后 shard 大小变化 | — |
| **EC chunk** | 流式 EC 的固定分块大小，默认 8MiB；内存约 `(k+m) × chunk` | — |
| **data_capacity** | 逻辑数据容量 = `k × group_count × stripes_per_group × shard_max_bytes` | — |
| **raw_capacity** | 物理规划容量 = `(k+m) × group_count × partition_capacity` | — |
| **expand（扩容）** | 增加 `group_count`，追加 partition，扩大 arcset 容量；不改变已有 shard | 增加一组 k+m 盘介质 |
| **prefix** | partition 目录（默认 2 位）+ 文件名 seq 前缀：`00/000D-...` / `00/001E.<ext>` / `00/002P.<ext>` | — |
| **status** | arcset 生命周期：`building` / `completed`；不再有 `defined` | — |
| **build_phase** | `building` 下的阶段：`data` / `ec` / `none`；查询时由 stripe 状态派生，不存 `t_arcset` | — |
| **health** | arcset 健康状态：`ok` / `degraded` / `failed`；由外部全量校验/恢复编排维护 | — |
| **completed** | 布局完整、可导出；由 `arcset complete` 设置，不表示全量 checksum/EC 校验通过；仍可 append / expand，不是封存态 | — |
| **complete** | 控制面命令：检查 DATA 行数、stripe 完整性和 checksum 字段后置 `completed`；不读 shard、不改 health | — |
| **parity_degraded** | EC/PAD 缺失或已知损坏的派生展示字段；查询时由 stripe `ec_state` 计算，不存 `t_arcset` | — |
| **import-parity** | arcset 控制面命令：消费 `stripe ec` / `stripe pad` 结果，登记 EC/PAD 行和副本；替代旧 `import-ec` | — |
| **import-recovered** | arcset 控制面命令：消费 `stripe recover` 的 DATA 结果，更新已有 DATA 行；替代旧 `import-shard --metadata-dir` | — |
| **export** | 对 `completed` arcset 生成 `arcset.json` 快照；不改变 status，不做数据校验 | — |
| **on_media** | 下游存储系统记录的介质写入状态；packfs 不记录 | 已写入介质 |
| **stripe operation** | 按 stripe 执行的 EC 生成/重算/恢复，幂等；调用/重试由外部调度器负责 | — |

## 命名冲突提醒

- `group` 在本项目中有两个含义：**分区组**与**正则捕获组**。文档中提到“分组数”时统一写 `group_count`；dataset 顺序使用 `dataset_seq`，不使用裸 `group`。
- 不使用：`tape layout prefix`（改为 partition prefix）、`tape group`（改为 partition group）、`tape count`（改为 partition_count）、`tape capacity`（改为 partition_capacity）。
- `taped` / `ON_TAPE` / barcode / slot / drive 属于下游状态，不进入 packfs 状态机。
