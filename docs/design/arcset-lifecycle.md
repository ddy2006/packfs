# Arcset 生命周期与工作流

> 术语见 [glossary.md](glossary.md)。packfs 只使用“分区组 / 分区 / 条带”，不感知下游介质类型。
> 命令与 DB 字段见 [commands-db.md](commands-db.md)；两层数据库见 [storage-architecture.md](storage-architecture.md)；大文件 EC 见 [ec-streaming.md](ec-streaming.md)。
>
> 2026-12 起，命名、partition、冻结与增量流程以 [shard-location.md](shard-location.md) 为准；本文已按新命令和 mark-built 冻结规则更新。生命周期、容量和 EC 状态机仍以本文为准。

## 1. 定义与容量

```sh
packfs arcset create --name=arc1 --target-root=/data/arcsets/arc1 \
                     --ec=8+4 --groups=2 --layout=raid3 \
                     --partition-width=2 --seq-width=3 \
                     --partition-capacity=18TB --shard-max-bytes=...

# 无 EC：只指定 k
packfs arcset create --name=arc2 --target-root=/data/arcsets/arc2 \
                     --ec=8 --partition-capacity=18TB ...
```

- `ec=k[+m]`：k 个数据分片 + m 个校验分片；不写 `+m` 表示 `m=0`（无 EC）。
  - `k` 范围 1..24；`m` 为 0 或 `{2,4,6}`；工程约束 `k+m ≤ 24`。
- `groups`：分区组数 `group_count`，缺省 1；每组 k+m 个分区（m=0 时为 k 个）。
- `layout`：分区布局，`raid3`（固定位置，默认）或 `raid5`（数据/校验逐条带旋转）；创建后不可修改，变更需新建 arcset。`m=0` 时只接受 `raid3`。
- `partition-width`：partition 目录数字位数，默认 2，最大 3；创建后不可修改。
- `seq-width`：文件名中条带序号的零填充位数，默认 3，允许 1..5；创建后不可修改，固定宽度，超过范围直接报错。
- `partition-capacity`：单个分区的容量；packfs 不关心它是磁带还是磁盘，也不关心是否压缩。
- `shard-max-bytes`：必填且 > 0；同一 arcset 下所有 dataset 的 `shard_max_bytes` 必须与 arcset 一致。`arcset append` 校验该值。
- `stripes_per_group = floor(partition_capacity / shard_max_bytes)`：`arcset create` 自动推导并写入 `t_arcset.metadata`，后续 placement 只读该参数；结果必须 ≥ 1。允许人工调整 metadata，但已有 DATA shard 后修改会改变逻辑映射，必须重建 arcset。
- 容量：
  - 逻辑数据容量（`data_capacity`） = `k × group_count × stripes_per_group × shard_max_bytes`
  - 逻辑 DATA 槽位 = `k × group_count × stripes_per_group`
  - 物理规划容量（`raw_capacity`） = `(k+m) × group_count × partition_capacity`
- 每个 partition 维护：
  - `partition_capacity`：总容量；
  - `used_capacity`：已写入 shard 的实际大小（压缩后）；
  - `available_capacity = partition_capacity - used_capacity`。
- shard 压缩率不同，`available_capacity` 会随写入变化；容量判断以实际 shard 大小为准，不以 dataset 原始字节数为准。
- 当前 group 放不下时尝试下一 group；所有 group 无空间，或单个 shard 超过目标分区 `available_capacity` 时，直接报错，由人工执行 `arcset expand` 后重试。不自动扩组。

## 2. 两阶段命名

### dataset 阶段（无分区前缀）

默认使用标准序号名（如 `0000.tar`、`0001.tar`），不带分区前缀；应用可通过 `dataset create --plan-file` 提供自定义 shard 名。arcset 阶段只增加 partition 目录和文件名前缀。

dataset 只识别“不带前缀”的文件名；shard 格式为 `bin` / `tar` / `iso`。bin 支持大文件跨 shard；tar/iso 不拆分文件，单文件或打包结果超过 `shard_max_bytes` 时 pack/import 直接失败，需要调大参数或改用 bin。`iso` 现有代码保留，但不纳入 FUSE 新功能。

### arcset 阶段（partition 目录 + seq 前缀）

采用 **partition 目录 + 文件名 seq 前缀**：

```text
<arcset_dir>/                  # $STORE_ROOT/arcsets/<arcset_key>/
├── 00/
│   ├── 000D-astro-0000.tar    # 数据
│   ├── 001E.tar                # EC
│   └── 002P.tar                # PAD（0 字节）
├── 01/
│   └── ...
└── arcset.json          # export 产物，按需生成
```

- `arcset create --target-root` 直接指定 `<arcset_dir>`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时使用 `$STORE_ROOT/arcsets/arcset_<id>` 并写入 `arcset_key` / `default_root`。
- **partition 目录**：`partition-width` 位零填充数字，默认 2 位（`00..99`），最大 3 位（`000..999`）。`partition = group_no × (k+m) + pos`，全局从 0 开始。
- **文件名**：
  - 数据：`<seq>D-<dataset_key>-<dataset 原 shard 文件名>`
  - EC：`<seq>E.<ext>`
  - PAD：`<seq>P.<ext>`（0 字节）
- **每个 partition 目录内 `seq` 必须递增且唯一**；同一 stripe 在该 partition 只有一个 shard（DATA/EC/PAD）。
- `m=0` 时只有 DATA 文件，不生成 EC/PAD；最后一条带不足 k 个也合法。
- `seq`：分区组内条带序号，0-based；按 `seq-width` 零填充，默认 3，最大 5。
  - **固定宽度**：超过 `10^seq-width - 1` 直接报错，不自然增位；否则字典序会乱，影响串行介质写入顺序。
- `dataset_key`：arcset 内唯一，`[A-Za-z0-9_]+`；缺省 `ds<dataset_uid 前 8 位>`（如 `ds3f2a1c9b`），可显式指定；冲突直接报错。
- `pos`：条带内位置，0..k-1 数据，k..k+m-1 校验。
- `partition` 按 layout 计算：
  - **raid3**：`group_no × (k+m) + pos`。
  - **raid5**：`group_no × (k+m) + ((pos + seq) % (k+m))`。
- 布局只影响 partition 目录，不影响文件名格式；`D/E/P` 始终表示 shard 角色。
- 示例（k=8, m=4, group 0, partition-width=2, seq-width=3）：
  - raid3, seq=0：`00/000D-astro-0000.tar`、`08/000E.tar`、`05/000P.tar`。
  - raid5, seq=1：数据 pos=0 → partition 1 → `01/001D-astro-...`；EC pos=8 → partition 9 → `09/001E.tar`。
- 拷贝到串行介质时，直接拷贝一个 partition 目录的内容并去掉目录层；文件名以 `seq` 开头，按字典序即为写入顺序。
- 解析规则：
  - 数据：`^(\d{2,3})/(\d+)(D)-([A-Za-z0-9_]+)-(.+)$`
  - EC/PAD：`^(\d{2,3})/(\d+)([EP])\.(.+)$`
  - 目录宽度按 `partition_width`、seq 宽度按 `seq_width` 校验；排序依赖固定宽度。
- `partition_count > 10^partition_width - 1` 时直接报错；2 位（99）在 k+m≤24、4 组（96）内够用，超过则创建时选 3 位。

raid5 布局示例（k=4, m=2, k+m=6，每行一个 stripe）：

```text
seq=0  D D D D E E
seq=1  E D D D D E
seq=2  E E D D D D
seq=3  D E E D D D
seq=4  D D E E D D
seq=5  D D D E E D
seq=6  D D D D E E
```

布局对比：

| layout | 读取路径 | 空间利用 | 默认 |
|--------|----------|----------|------|
| raid3 | 正常只读数据分区；出错才读 EC 分区 | EC 集中在专用分区，可能浪费容量 | ✅ |
| raid5 | 可并发读多个分区；按条带轮转 | EC 与数据共享分区，EC 大小取同条带最大 shard，利用率通常更高 | — |
- 数据 shard 的 `seq` 直接写在文件名中，用于定位同一个 stripe；条带内 `pos` 仍由 DB/manifest 记录。
- manifest 必须随 shard 集合一起移交；DB/manifest 中保留 `logical_path`、`dataset_key`、`seq`、`pos`。`original_name` 当前未持久化，不纳入契约；需要原名时从 `logical_path` 去掉 `<partition>/<seq>D-<dataset_key>-` 前缀还原。
- EC/PAD 的 `<ext>` 使用同条带数据 shard 的格式与压缩后缀（如 `.tar`、`.tar.zst`）。
- 解析规则见 §2；文件名中的原文件名可包含 `-`，但不得含路径分隔符。
- 不做存量命名兼容；新版本从零开始。

## 3. dataset_key 的选择

- 缺省：`ds<dataset_uid 前 8 位>`，如 `ds3f2a1c9b`；跨库稳定，不需要名称清洗。
- 显式指定：`arcset append --dataset-key=astro`；按 `[A-Za-z0-9_]+` 校验。
- 唯一性：arcset 内唯一；冲突直接报错。
- key 在 append 时确定并写入 `r_arcset_dataset_ref` 与 manifest；之后不随 dataset 名称变化。
- manifest / DB 保存 `dataset_key → dataset_uid/name` 映射，取出后可还原。
- 需要更好的可读性时显式指定名称；缺省不再使用名称清洗。

### 3.1 dataset 生命周期与冻结

- 每个 dataset 一个 SQLite 文件，默认当前目录的 `dataset.db`；保存 `t_dataset` / `t_file` / `t_segment` / `t_shard`（仅 DATA）/ 构建期 `t_shard_replica`（`mark-built` 清空）；应用可附加自定义表，packfs 不删除。
- `t_dataset.status`：`building` → `built`；`dataset create` 只写计划，`shard pack` + `dataset import-shard` 逐个生成 packed shard；全部 packed 后 `dataset mark-built` 置 `built` 并冻结。
- 配置 PG 时，`dataset create` / `import-shard` / `mark-built` 同步 `t_dataset_ref` 与 `t_dataset_shard_summary`（历史 dataset 可用 `dataset register` / `sync` 补登记）。
- `arcset append` 复用/补登记 PG dataset 摘要并注册 `r_arcset_dataset_ref`，分配 `dataset_key` / `append_order`；允许 dataset 处于 `building`，不冻结 SQLite。
- 不记录 relation 的 registered/absorbed 状态；arcset `t_shard` 中 DATA 行是否存在表示该 shard 是否已导入。
- 一个 dataset SQLite 只加入一个 arcset；需要第二份归档时重新创建 dataset。

## 4. dataset 逻辑顺序

- `t_shard.seq`（`dataset_seq`）是 dataset 内唯一权威顺序。
- 默认计划：`dataset create` 按文件扫描/分组顺序分配 seq。
- 自定义计划：`plan.tsv` 的行顺序决定 seq；同一 `shard_name` 首次出现的顺序分配。
- 不再支持 `shard_sort_regex` / `shard_sort_index`，运行时也不排序。需要自定义顺序时，在生成 `plan.tsv` 的脚本里完成排序。
- `arcset import-data-shard` 只使用 `dataset_seq`；导入顺序不影响逻辑位置。

### 4.1 作用边界

- 逻辑顺序只决定 DATA shard 的全局槽位，不在 dataset SQLite 中产生 `partition` / `stripe_seq` / `pos` 等物理位置字段。
- `global_order = 前面 dataset 的 shard_count 之和 + dataset_seq`；前面的 dataset 按 `append_order` 确定。
- dataset 的 `t_shard.seq` 是本地序号；映射后以 `t_stripe.group_no` / `stripe_seq` 和 `t_shard.pos` / `partition` 为准。
- 顺序不改变 shard 内容、checksum 或原文件名；arcset 阶段只增加 partition 目录和文件名前缀。
- 同一 dataset 的 shard 可以乱序导入；条带允许暂时存在空洞，后续 shard 填入。
- 首版不支持将已有 dataset 从一个 arcset 迁移到另一个 arcset；需要第二份归档时重新创建 dataset。

## 5. 逻辑位置、填充与扩容

### 5.1 逻辑位置公式

```text
global_order  = 前面 dataset 的 shard_count 之和 + dataset_seq
stripe_global = global_order / k
group_no      = stripe_global / stripes_per_group
stripe_seq    = stripe_global % stripes_per_group
pos           = global_order % k
```

`partition` 按 `layout`：

```text
raid3: group_no * (k+m) + pos
raid5: group_no * (k+m) + ((pos + stripe_seq) % (k+m))
```

- 所有序号 0-based。
- 一个 group 有 `stripes_per_group` 个条带，每个条带 k 个逻辑 DATA 槽位。
- 总逻辑 DATA 槽位 = `k × group_count × stripes_per_group`；`global_order` 超出时报错，人工 `arcset expand`。
- 只要 `global_order` 在容量内，任意 `dataset_seq` 都可直接导入；例如 0、1、3、2 合法。
- 允许逻辑槽位暂时空洞；同一个 stripe 的后续 shard 到达后直接填入对应 `pos`。

### 5.2 条带与分区分配

1. 条带按 `(arcset, group_no, stripe_seq)` 幂等创建/复用；不使用“最早未满条带”动态扫描。
2. `m>0` 时，缺失的 DATA 位置可用 PAD（0 字节）补齐；`m=0` 时不补 PAD，最后一条带可不足 k，后续 dataset 继续填充。
3. 每个 shard 导入前检查实际文件大小：`file_size <= shard_max_bytes`；超限直接报错，不换组。
4. 不再按 partition 执行 `SUM(t_shard.file_size)`；容量由逻辑槽位保证：每个 stripe 在每个 partition 最多一个 shard，一个 partition 最多 `stripes_per_group` 个 shard，且每个 shard ≤ `shard_max_bytes`，因此总用量 ≤ `stripes_per_group × shard_max_bytes ≤ partition_capacity`。
5. 每个 stripe 在每个 partition 最多一个 shard；一个 partition 可容纳多个条带的 shard。
6. 条带 `padded_size` = 该条带最大 DATA shard 大小；EC shard 大小 = `padded_size`，较小的 DATA 在 EC 计算时补零。
7. `shard_max_bytes` 同时是 DATA/EC/PAD 的实际大小上界；压缩后大小超过该值同样拒绝。

### 5.3 PAD 替换与条带重算（仅 m>0）

1. 目标逻辑槽位已有 PAD 时，`arcset import-data-shard` 直接替换该 PAD 行为 DATA。
2. 被替换的 stripe 必须整体重算 EC：若该 stripe 已有 EC 行或 `ec_state=ready/stale`，删除 EC 行并置为 `stale`；从未有 EC 则保持 `pending`。
3. 再跑 `stripe ec` 重新生成 m 个 EC；`arcset import-parity` 成功后恢复 `ready`。
4. 先 `stripe pad` 后导入 DATA 是允许的；已生成的 EC 会失效，必须重算。
5. packfs 不实现流水线调度；每个 stripe 的 EC 操作必须幂等，外部调度器可并行/重试。

### 5.4 持久化

不新增 `t_partition` 表：

- `partition_capacity`、`shard_max_bytes`、`stripes_per_group` 存在 arcset metadata；
- `used_capacity` 仅用于 show/export 展示，由 `SUM(t_shard.file_size) JOIN t_stripe ON t_stripe.id=t_shard.stripe WHERE t_stripe.arcset=? AND t_shard.partition=?` 计算；import 路径不再执行该查询。
- `available_capacity = partition_capacity - used_capacity`；
- `partition_count = group_count × (k+m)`，由 `group_count` 推导。

这样避免容量字段与 shard 记录不一致；`used_capacity` 随 shard 增删自动更新。EC 任务表/重试/并行度属于外部流水线，不在 packfs 内设计。

### 5.5 扩容

```sh
packfs arcset expand --id=1 --add-groups=2
```

- 增加 `group_count`，追加 `add-groups × (k+m)` 个 partition；已有 shard 与 stripe 不变。
- `stripes_per_group` 不变；已有 `global_order -> location` 映射不变。
- 新容量位于更高的 `global_order`；后续 dataset 按逻辑顺序使用新 group。
- `layout` 不随扩容改变。
- 必须显式执行；没有空间时直接报错，不自动扩容。
- `health != ok` 时不允许扩容。

## 6. 状态模型（分层）

状态按存储层归属，不做跨层统一状态机：

| 对象 | 存储 | 状态 |
|------|------|------|
| dataset SQLite | 本地 SQLite | `t_dataset.status`：`building` / `built`；所有 shard packed 且 `dataset mark-built` 后 `built` |
| dataset shard | dataset SQLite | `planned` / `packed`；失败不落 `failed`，仍为 `planned` |
| stripe | PG | `t_stripe.ec_state`：`none` / `pending` / `ready` / `stale`；`open/full/ec_ready/stale` 由计数和 `ec_state` 派生 |
| arcset | PG | `status` / `health`；`build_phase` / `parity_degraded` 仅查询时由 stripe 派生 |
| arcset shard | PG | 行存在即已写入；归属 stripe；`missing` / `corrupt` 由校验与 health 表达 |
| 介质 | 下游 | `on_media`，packfs 不记录 |

| 字段 | 取值 | 说明 |
|------|------|------|
| `status` | `building` / `completed` | 生命周期主状态；不再有 `defined` |
| `build_phase` | `data` / `ec` / `none` | 查询时由 stripe 派生，不存 `t_arcset` |
| `health` | `ok` / `degraded` / `failed` | 数据健康/恢复状态，由外部全量校验/恢复编排维护 |
| `parity_degraded` | true / false | 查询时由 stripe `ec_state` 派生，不存 `t_arcset` |

不再有 `defined` / `encoded` / `complete` / `ready` / `finalize`。`stripe validate` 不置 `completed`；`arcset complete` 做元数据完整性检查后显式转换。`completed` 仍可 append/expand。对象模型见 [objects.md](objects.md)。

### 6.1 status 与派生阶段

```text
building
  ├── m=0：import-data-shard ──────────────────────┐
  │                                          │
  └── m>0：stripe pad + import-parity        │
        → stripe ec + import-parity           │
        ▼                                    │
   全部 stripe ec_ready                      │
        └────────────────────────────────────┤
                                             ▼
                                      arcset complete
                                             ▼
                                  completed（布局完整，可导出）
  │ append 新 dataset
  └──> building ──> ... ──> completed
```

| status / phase | 含义 |
|----------------|------|
| `building` / `none` | 已创建但暂无 dataset，或 m=0 且 import-data-shard 已完成 |
| `building` / `data` | m>0 时存在 open stripe；数据 shard 构建中，append 允许 |
| `building` / `ec` | m>0 且全部 stripe full，但存在 `pending` / `stale` 的 EC |
| `completed` / `none` | 布局完整、可导出；不表示全量校验通过；可 append/expand |

- `build_phase` 由 stripe 查询时派生，不存 `t_arcset`。
- `arcset create` 直接进入 `building`；空 arcset 由 relation 数表达，不设 `defined`。
- append 在 `building`、`completed` 允许；不因其他 stripe 正在 EC 而阻塞。`completed` 追加新 dataset 时回到 `building`。
- expand 只增加 `group_count` 和 partition，不改变 `layout`、已有 stripe；`completed` 下 expand 后仍是 `completed`。

### 6.2 health

| health | 含义 |
|--------|------|
| `ok` | 数据 shard 完整且校验通过；EC/PAD 是否完整由派生的 `parity_degraded` 单独展示 |
| `degraded` | 存在缺失/损坏 shard，但每组可用 shard ≥ k，可恢复 |
| `failed` | 某组可用 shard < k，无法恢复 |

```text
ok ──外部全量校验判定失败（≥k）──> degraded ──recover──> ok
                                  │
                                  └──<k──> failed
failed ──外部补齐 shard──> degraded
```

- `health` 与 `status` 正交：例如 `status=completed, health=degraded` 表示布局已完整但当前内容校验有问题。单 stripe `stripe validate` 不自动更新 `health`；全量汇总与状态更新由外部编排决定。
- `m=0` 时没有 EC，任意 DATA shard 缺失都会使某组可用 shard 数 `< k`，直接置 `failed`，不存在 `degraded`→`recover` 路径。
- `health != ok` 时暂停 append / expand / import-data-shard（新增 placement）；允许 `stripe validate` / `stripe recover` / `stripe ec` / `arcset import-recovered` / `arcset import-parity` / `arcset complete` 等修复路径。complete 只检查布局，不代表数据已修复。
- `stripe recover` 只重建 DATA，不重建 EC；EC 修复用 `stripe ec`。两者都只写文件和元数据，不更新 `health`；`parity_degraded` 是查询时由 stripe 派生的展示值。

### 6.3 操作矩阵

| status | append | expand | import-data-shard | import-recovered | import-parity | stripe validate | complete | export | stripe recover |
|--------|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|
| building | ✅ | ✅ | ✅ | ✅（修复已有 DATA） | ✅ | ✅ | ✅（m=0 DATA 完整；m>0 全部 ec_ready） | ❌ | ✅ |
| completed | ✅（回 building） | ✅ | —（先 append） | ✅（修复已有 DATA） | ✅（修复 EC/PAD） | ✅ | ✅（幂等） | ✅ | ✅ |

- `stripe pad` / `stripe ec` / `stripe recover` 是数据命令，不改变 arcset 状态；`import-parity` 写 EC/PAD 元数据。
- `completed` 下 `import-recovered` / `import-parity` 只用于修复已有行，不改变 `status`；`import-data-shard` 仍要求先 append 回到 `building`。
- `stripe list` / `stripe show` 只读，不参与状态矩阵。
- `complete` 只做元数据完整性检查；`export` 是快照，不是状态转换，可重复执行。
- `health != ok` 时暂停新增 placement 的写操作；允许 stripe validate / recover / ec、arcset import-recovered / import-parity、complete 等修复路径。

### 6.4 `completed` 的语义

`completed` 表示**布局完整、可导出**，不是“全量 checksum/EC 校验通过”：

- 由 `arcset complete --id` 显式设置；只检查 PG 元数据，不读 shard 文件。
- 至少一个 stripe；检查 dataset DATA 行数与 `shard_count` 一致；`m>0` 时每个 stripe full、`ec_state=ready`，DATA/EC 有 checksum，PAD `file_size=0`。
- 不修改 `health`；`parity_degraded` 由 stripe 派生。
- 仍可 append / expand；append 新 dataset 会回到 `building`，需要重新 `complete`。
- 下游应在 `completed` 后导入；arcset 发生变化后需要重新导入。
- 不再有 `finalize` / `ready`；封存状态没有必要。
- `arcset export` 只要求 `completed`，manifest 带出 `health`/`parity_degraded`；export 是快照，不是验收。

## 7. 阶段与校验

1. **append dataset**
   - 允许 dataset SQLite `status=building` 或 `built`；在 PG 复用/创建 `t_dataset_ref` 并同步 dataset/shard 摘要，写 `r_arcset_dataset_ref`，分配 `dataset_key` / `append_order`。
   - append 不构建 shard、不冻结 SQLite；冻结由 `dataset mark-built` 完成。
   - append 校验 dataset 的 `shard_max_bytes` 与 arcset 一致且 > 0；`arcset import-data-shard` 校验实际 shard 大小不超过该值。
   - 不因其他 stripe 正在 EC 而阻塞；替换目标 PAD 时，由 `import-data-shard` 把受影响 stripe 置为 `stale`（已有/曾有 EC）；从未有 EC 则保持 `pending`。
   - 若 arcset 为 `status=completed`，追加新 dataset 时回到 `building`。
2. **import data**
   - `arcset import-data-shard` 每次登记一个已 packed DATA shard；直接使用 dataset SQLite 中的 shard，不重新生成。
   - 按 `global_order = 前面 dataset 的 shard_count + dataset_seq` 计算固定逻辑槽位，创建/复用 `t_stripe`，写 PG `t_shard(DATA)`；不自动写默认副本记录；导入顺序任意。历史 dataset 缺摘要时按 `t_dataset_ref.sqlite_path` 自动补登记。
   - **不移动/复制文件**；物理文件留在原副本，跨节点/介质由 `shard copy` 或下游完成。
   - 一个 dataset 只加入一个 arcset；需要第二份归档时重新创建 dataset。
   - 若目标逻辑槽位已有 PAD，替换 PAD 行；已有 EC 行或 `ec_state=ready/stale` 时删除 EC 行并置 `stale`，从未有 EC 则保持 `pending`。
   - 每批完成后做数据阶段校验：文件存在、size、checksum、shard 数。
3. **EC/PAD**
   - `m=0` 时没有 EC/PAD：`import-data-shard` 后即可 `arcset complete`；`stripe validate` 只报告 stripe DATA。
   - `m>0` 时数据命令 `stripe ec` 按 stripe 生成 EC，`stripe pad` 为不满 stripe 生成 0 字节 PAD；两者都不写 PG。
   - `arcset import-parity` 消费 EC/PAD 元数据，写/替换 PG `t_shard(EC/PAD)`；仅临时/额外副本写入 `t_shard_replica`；EC 行齐全后把该 stripe `ec_state` 置为 `ready`，只导入 PAD 时保持 `pending`；`arcset complete` 清空 arcset 的 PG 副本记录。
   - DATA 不在本节点时先用 `shard path` 查看副本，必要时 `shard copy` staging；不可访问则 `NEED_STAGE`。
   - 按 [ec-streaming.md](ec-streaming.md) 分块流式编码，禁止整 shard 读入内存；同一 stripe 重跑必须幂等。
   - EC/PAD 导入完成后执行 `arcset complete`；`validate` 不置 `completed`。
4. **validate（stripe 级 DATA 校验）**
   - `stripe validate` 只校验一个 stripe 的 DATA 位置，不读 EC，不做 RS；`stripe recover` 按 stripe 恢复坏 DATA。
   - 参数为 `--arcset-id`、`--group`（缺省 0）、`--stripe-seq`（必填）；全量校验由外部按 stripe 循环调用。
   - 失败返回失败 DATA shard 数量和位置；不更新全局 `status`/`health`。
   - EC shard 不预校验；DATA 失败后由恢复流水线按需取回 EC，用 `shard verify` 校验，集齐 k 个 survivor 后用 `stripe recover` 按 stripe 恢复。
   - `validate` 只报告单 stripe 结果；`health` 的全量汇总由外部编排处理。
5. **complete（元数据完整性检查）**
   - `arcset complete --id=ID` 检查 DATA 行数、stripe 完整性、类型和 checksum 字段；不读 shard 文件。
   - `m>0` 时要求每个 stripe full 且 `ec_state=ready`。
   - 成功后置 `status=completed`；不修改 `health`；`parity_degraded` 为派生字段。
6. **export（按需，不是状态）**
   - 从 PG 生成 `arcset.json`；要求 `status=completed`，可重复执行，arcset 变化后重新导出。
   - manifest 原样带出 `health` / `parity_degraded`（派生值）；export 是快照，不是验收。

## 8. 取回后校验与 recover

- 下游取回 shard 到工作目录后，packfs 用 `shard verify` 重新校验 checksum；`stripe validate` 只报告 stripe 级 DATA 结果，health/status 更新由外部编排处理，不做 RS 校验。
- 每条带 k+m 个 shard，至少需要 k 个可用（数据或校验均可）才能恢复。
- `m=0` 时任意 DATA shard 缺失即不可恢复（可用 shard 数 `< k`），直接置 `failed`。
- 恢复能力：
  - `stripe recover`：只重建该 stripe 的全部坏 DATA。
  - EC 修复：`stripe ec` 重新生成全部 m 个 EC，再 `arcset import-parity`。
  - PAD 缺失：`stripe pad` 重新生成 0 字节文件，再 `arcset import-parity`。
- 恢复流程：
  1. `stripe recover` 从 PG 定位条带与位置，校验 k+m 个位置；数据命令只读 shard、写重建文件。
  2. 选 k 个有效 survivor；可用 shard 数 `< k` 时恢复失败。
  3. 按 [ec-streaming.md](ec-streaming.md) 分块 RS 解码重建；重建后逐个校验 BLAKE3 checksum，必须与 PG 记录一致；不一致视为恢复失败。
  4. 重建结果由 `arcset import-recovered` 入库；EC/PAD 由 `arcset import-parity` 入库。
  5. `stripe validate` / `stripe recover` 不更新全局状态；`health` 由外部编排处理，`parity_degraded` 查询时由 stripe 派生。
- checksum 不因 recover 改变；元数据命令只更新 shard 行和副本，不改变 arcset `health`。
- dataset SQLite 保持冻结，不写入 recover 结果。
- PAD 缺失按全零处理，可直接重新生成空文件，不必从下游取回。
- recover 只操作工作目录中的文件，不感知介质；文件由下游按命名放置。
- 若 arcset 已导出，recover 完成后重新生成 `arcset.json`，并通知下游同步修复后的 shard；数据组织不变。

## 9. 导出（arcset 范围）

`arcset export` 按需生成移交产物：

1. 只对 `status=completed` 的 arcset 生成 `arcset.json`。
2. 从 PG 读取 arcset、dataset 关系、DATA/EC/PAD shard 清单；manifest 记录 `dataset_uid`、`dataset_key`、`sqlite_path` 和 shard 清单。
3. 不复制 dataset SQLite，不生成 arcset 范围 `packfs.db`。
4. 不改变 `status`，可重复执行；arcset 变化后重新 export。
5. 不对 shard 文件做存在性、checksum 或 EC 校验；manifest 带出 `health` / `parity_degraded`，下游自行验收。

不再有 `finalize` 状态转换。

## 10. 待决问题

1. PG 的部署、备份与高可用方案（后续再定）。
