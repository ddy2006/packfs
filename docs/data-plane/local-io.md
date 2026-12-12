# 百 GB 级 Shard 数据面 I/O 与 checksum 设计

> 状态：P0 代码完成，5GB 预检通过；P1a 并行 hash 已实现并通过 5GB 实测；P1b 暂不触发；后续章节是未来扩展参考。
> 范围：`shard pack`、`shard preload`、`stripe ec`、`stripe recover`、`stripe validate` 的共享数据面 I/O；对象是 100 GB 级 shard。
> 关联：[../design/ec-streaming.md](../design/ec-streaming.md)、[ec-benchmark.md](ec-benchmark.md)、[benchmark.md](benchmark.md)、[../design/shard-location.md](../design/shard-location.md)。
> 原则：**元数据面记录，数据面计算；分块流式，不整文件入内存；当前只做单节点最小闭环，不提前引入分布式/自适应复杂度。**
>
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256。文中 2026-12-12 之前标注 SHA-256 的实测数字保留为历史基线；当前实现和并发模型以第 4、5 节及 [../design/checksum.md](../design/checksum.md) 为准。

## 0. 当前最小实现范围

当前目标只有一个：在单节点、8+4、机械盘 RAID 上，尽快得到可信的 EC 生成/校验/恢复基线，并避免 100 GB 级操作的整文件内存和重复 I/O。

### 0.1 当前必须做

1. `dataset create` 只做元数据计划：路径、大小、分组；不计算源文件 checksum。
2. `dataset mark-built` 默认只检查状态、数量、存在性和大小；不重新全量计算 checksum。
3. 新增 `shard preload`：对已有 shard 文件做一次流式 checksum，生成 metadata TSV；25/50/100 GB 数据用硬链接，不复制。
4. `shard pack`：bin 路径改为分块流式读、流式写、写时计算 shard checksum；不再整 segment 进内存。bin 的旧实现和新实现都放在 `internal/shardio`，由 `--io-mode=legacy|stream` 选择。
5. `stripe ec`：EC 输出写时计算 checksum，写入 metadata；不再缺 EC checksum。旧编码路径保留为 `legacy`，新路径为 `stream`。
6. `stripe recover`：恢复输出写时计算 checksum；不再写完后重读。旧恢复路径保留为 `legacy`。
7. 新增最小 `internal/shardio`：bin 打包双路径、分块 Reader/Writer、HashWriter、固定大小 BufferPool、同步 `ReadAt`/`WriteAt`；默认 chunk 8 MiB。tar/iso 暂不纳入。
8. 数据命令可以只读 SQLite/PG 定位 shard；**绝不能写元数据**。当前不引入 plan/result 文件格式。
9. `stripe validate` 已收敛为 stripe 级 DATA checksum；`shard verify` 负责 DATA/EC/PAD 逐 shard 校验；`validate-plan` / `import-validation` 拆分后置。
10. 测试仍以 `examples/ec-bench` 为主；先跑 8+4；25/50/100 GB 用 preload，200 GB 用流式 pack。

### 0.2 后续需要，当前不实现

| 特性 | 为什么以后需要 | 触发条件 |
|---|---|---|
| plan/result L2（不可变 plan 文件） | 数据面不再读 DB，便于多实例、重试、离线复现 | 单节点基线完成且需要多实例/分布式 |
| L3（队列/对象存储 transport） | 跨节点 worker 和统一调度 | 真正进入分布式部署 |
| `stripe validate` 拆分 | 元数据检查与数据校验分离，便于并行验证 | 需要分片验证或多实例 |
| 设备自动探测、I/O profile 自动调参 | HDD RAID/SSD/NVMe 差异大，固定参数不适合规模化 | 有 NVMe 或其他介质实测数据后 |
| `io_uring` / `O_DIRECT` | NVMe 深队列、基准测试绕过 page cache | NVMe 实测显示同步 worker 或缓存干扰成为瓶颈 |
| 多实例锁/租约/内存预算 | 单节点多实例、同 arcset 并发 | 需要单节点多实例 |
| chunk/worker/queue/metrics/progress 参数 | 按实测调优和可观测性 | 基线暴露瓶颈后 |
| `pack-bench` / `recover-bench` | 分别优化 pack 和恢复，不与 EC 混测 | EC 基线完成 |
| 4+2/8+2、NVMe、400 GB 对比 | k+m、介质、超大档位扩展 | 8+4/HDD 基线完成且需求明确 |
| 可选输入 checksum 校验 | 防止用损坏的 DATA/survivor 生成 EC/恢复 | 生产正确性要求提高时 |

这些内容保留在本文后续章节，作为未来需求明确后的扩展，不进入当前实现。

### 0.3 明确不纳入（当前和默认设计都不需要）

| 特性 | 原因 |
|---|---|
| 用 `/dev/shm` 承载 100 GB shard/EC 输出 | 占用 RAM、双份拷贝、多实例易 OOM；直接写目标文件更简单 |
| 新增 `registered` 状态 | 现有 `planned`/`packed` 足够，不增加 schema 状态 |
| 每次写完读回全量校验 | 写时 checksum 已覆盖生成内容；全量读回使 I/O 翻倍，正确性由后续 validate/恢复校验保证 |
| 通用 import 事务框架 | 不做框架；每个 import 只保证自身最小事务和幂等即可 |
| 全 k+m、全磁盘、全核数、全实例矩阵 | 测试成本和信息增益不成比例 |
| 16+8、m>6 | 超出当前 m 约束，不合法 |
| 8+6 实测 | 只做分析；磁带开销高，当前无 6 重容错需求 |

### 0.4 兼容模式与基线对比

同一二进制保留旧实现和新实现，便于在同一环境、同一数据上做性能对比。

```text
--io-mode=stream|legacy
PACKFS_SHARDIO_MODE=stream|legacy
```

优先级：命令参数 > 环境变量 > 默认 `stream`。

| 操作 | `legacy` | `stream` | 说明 |
|---|---|---|---|
| `shard pack` (bin) | 旧 `makeBin`：整 segment 读入内存 | 分块读写、buffer 复用、写时 checksum | 两套实现都在 `internal/shardio` |
| `shard pack` (tar/iso) | 传统实现 | 传统实现 | `--io-mode` 不影响 tar/iso |
| `stripe ec` | 旧 `EncodeStripeStreaming` | 新编码器：buffer 复用 + 写时 EC checksum | 旧路径 EC checksum 为空 |
| `stripe recover` | 旧重建 + 写完后二次读取 | 新重建 + 写时 checksum + 校验后 rename | 旧路径保持二次读 |
| `dataset create` | 计算源文件 checksum | 不计算源文件 checksum | 用于复现旧基线 |
| `dataset mark-built` | 全量重读 shard checksum | 只检查状态、数量、存在性、大小 | 用于复现旧基线 |
| `shard preload` | 无 | 流式 checksum + metadata TSV | 新功能，不做旧路径 |

约束：

- `internal/shardio` 只负责 bin 容器、通用分块 I/O、checksum 和原子发布；RS 编解码仍在 `internal/ec`。
- tar 暂不纳入；以后需要 tar 流式打包时再加。ISO 不纳入，iso9660 writer 的整体构建方式不适合当前分块模型。
- `legacy` 用于基线，不作为默认；默认始终是 `stream`。
- `legacy` 的 EC 路径不计算 EC checksum，与新路径的差异要在结果中单独标注，不能直接当作纯 I/O 差异。
- `stream` 的 bin/EC/recover 输出使用 `.tmp` + `fsync` + `rename`；`legacy` 的 bin 直接写目标文件。对比时要把原子发布成本计入 `stream`，不能只看读写字节。

### 0.5 `unpack` 与 `copy` 的补充范围

`unpack` 和 `copy` 也是百 GB 级数据面操作，必须使用同一套 chunk 和内存约束；但它们与 pack/EC 的访问模式不同。

| 操作 | 访问模式 | 默认内存 | 说明 |
|---|---|---:|---|
| `shard unpack`（bin） | 按 segment 读 shard，顺序写原始文件 | 1 × chunk | 不整 shard 读入内存 |
| `shard copy` | 顺序读 + 顺序写 | 1 × chunk + 写 buffer | 拷贝时同步 checksum，不二次读 |
| FUSE mount | 随机 `ReadAt` | FUSE 请求大小 + 可选缓存 | 单独 `ReaderAt` / `RangeReader`，不套顺序 pipeline |

约束：

- `unpack` 的未压缩 bin：每个 segment 用 `CopyRange` 流式写入；多 shard 拼一个文件时使用 `WriteAt`。
- `unpack` 的 segment 压缩：按 `Csize` 取压缩范围，流式解压后写输出；不能先解压整个 segment。
- `unpack` 的 shard 压缩：没有随机访问能力；`stream` 模式先流式解压到临时文件，再按 segment 写输出；临时文件不放在 tmpfs，失败时删除。
- `unpack` 的 tar/iso 暂保持传统实现；tar 可后续流式化，ISO 继续作为已知限制。
- `copy` 使用 `AtomicWriter`：`.tmp` + 写时 checksum + `fsync` + `rename`；checksum 不一致不发布。
- FUSE 的未压缩随机读不能套 8 MiB 顺序 chunk；后续单独提供 `ReaderAt`/句柄缓存。segment 压缩不能在 mount 读路径一次分配整个 segment；shard 级压缩的 100 GB mount 暂不纳入 `stream` 路径。详细目标设计见 [../design/fuse.md 5.4](../design/fuse.md#54-百-gb-级随机读与压缩路径后续实现)。
- `--io-mode=legacy` 保留旧的整 shard `os.ReadFile` 实现，仅用于基线对比；默认 `stream` 不允许整 shard 入内存。

## 1. 问题

以下是 P0 前的现状；P0 的修复范围见第 0 章和第 11 章。主要问题不是 SHA-256 算法本身，而是 I/O 路径和职责边界：

- `dataset create` 在元数据命令里计算源文件 SHA-256，100 GB 档约 2 小时。
- `dataset mark-built` 写完后重新读取全部 shard，再次计算 SHA-256，100 GB 档约 1.5–2 小时。
- `shard pack` 的 `readSourceSegment` 一次分配整个 segment，100 GB shard 约 100 GB RSS；压缩路径还会回读输出文件算 checksum。
- `stripe ec` 生成 EC 文件后没有计算 EC shard 的 checksum，`arcset import-parity` 写入空 checksum。
- `stripe recover` 重建完成后再次读取恢复文件，产生二次 I/O。
- 没有统一的 I/O profile；HDD RAID、SATA SSD、NVMe 使用相同 chunk/并发假设。
- 没有统一的进度、阶段耗时和内存/队列指标，百 GB 操作只能靠外部 `/proc` 采样。

### 1.1 耗时核对

“100 GB 档 `dataset create` 约 2 小时”要按该档总输入核对，而不是按一个文件：

```text
100 GB 档 = 8 个文件 × 约 99 GB ≈ 791 GB
791 GB / 7200 s ≈ 110 MB/s
```

按 dcu HDD RAID 实测顺序读 314–513 MB/s，791 GB 的理想时间约 1540–2520 秒（26–42 分钟），不是 500 秒。当前约 110 MB/s 的差距说明读取路径/checksum 没有优化，但不能只归因于 HDD 并发：

- `dataset create` 当前是单线程扫描 + 单线程 SHA-256；`mark-built` 实测约 111 MB/s、CPU 98.7%，更像 SHA-256 CPU 限制，而不是磁盘并发限制。
- `io.Copy` 默认 32 KiB buffer，对百 GB 顺序读偏小；增大 buffer 和并行文件可以改善，但单个 SHA-256 流仍然串行。
- 去掉默认源文件 checksum 后，`dataset create` 只做路径/大小/分组扫描，耗时应从小时级降到秒/分钟级。
- 如果必须保留 checksum，应在数据面并行读取多个独立 shard；HDD RAID 同时 2–3 个流可能合适，但必须实测，不能固定。

## 2. 数据面与元数据面边界

checksum 是**元数据字段**，但它的计算属于**数据面**。元数据面只负责记录状态和 checksum 值，不负责读百 GB 数据。

| 操作 | 平面 | 职责 | checksum |
|---|---|---|---|
| `dataset create` | 元数据 | 扫描路径、大小、分组，生成 `planned` shard 计划 | 不计算 |
| `dataset add-replica` | 元数据 | 登记预置 shard 的路径/副本，状态仍为 `planned` | 不计算 |
| `shard preload` | 数据面 | 对已有 shard 文件流式计算 checksum，输出 metadata TSV | 计算 |
| `shard pack` | 数据面 | 流式读 segment、写 shard、同步计算 checksum | 计算 |
| `stripe ec` | 数据面 | 流式读 DATA shard、写 EC shard、同步计算每个 EC 的 checksum | 计算 |
| `stripe recover` | 数据面 | 读存活 shard、重建缺失 shard、同步计算 checksum | 计算 |
| `dataset import-shard` | 元数据 | 消费 TSV，写 `packed`、文件大小、checksum、副本 | 只记录 |
| `arcset import-data-shard` / `import-parity` / `import-recovered` | 元数据 | `import-data-shard` 建立 DATA placement；`import-parity` 记录 EC/PAD；`import-recovered` 更新恢复的 DATA | 只记录 |
| `arcset validate-plan` | 元数据 | 检查 arcset 数量、placement、副本、期望 checksum，输出验证计划 | 不计算 |
| `shard verify` | 数据面 | 消费验证计划，读取 DATA/EC，校验 checksum；不做 RS | 校验 |
| `arcset import-validation` | 元数据 | 消费验证结果，更新 health/status | 只记录 |
| `dataset mark-built` | 元数据 | 检查状态、数量、存在性、大小 | 默认不重读 |

### 2.1 命令边界：plan / data / import（后续目标，当前不实现）

严格分离不是让数据面完全不知道 shard 描述，而是禁止**数据面打开 SQLite/PG 写元数据，或元数据命令读取大文件内容**。推荐统一为三段：

```text
metadata plan  -> data execute -> metadata import
```

| 流程 | 元数据计划 | 数据面执行 | 元数据导入 |
|---|---|---|---|
| dataset pack | `dataset plan-pack` 输出 shard/segment 计划 | `shard pack --plan` | `dataset import-shard` |
| prebuilt | `dataset plan-preload` / `add-replica` | `shard preload --plan` | `dataset import-shard` |
| EC 生成 | `arcset plan-ec` 输出 stripe/路径/输出路径 | `stripe ec --plan` | `arcset import-parity` |
| 恢复 | `arcset plan-recover` 输出缺失 shard 和存活 shard 路径 | `stripe recover --plan` | `arcset import-recovered` |
| 校验 | `arcset validate-plan` 输出 shard/条带清单和期望 checksum | `shard verify --plan` | `arcset import-validation` |

数据面命令只消费 TSV/JSON 计划文件和 shard 文件，不直接写 SQLite/PG；元数据命令只做路径、大小、状态、placement 检查，不读取 shard 内容。

当前实现中 `shard pack` 读 dataset SQLite、`stripe ec`/`stripe recover` 读 PG，属于“数据命令顺带读元数据”的过渡状态。目标是改成 `--plan` 模式；兼容入口可以由编排层调用 plan/data/import 三步，但内部不能混在一起。

### 2.1.1 数据面是否可以只读元数据

可以，但这是**弱边界**，不是最终目标。按耦合程度分四级：

| 级别 | 数据操作的元数据访问 | 适用 | 主要问题 |
|---|---|---|---|
| L0 | 读 + 写 SQLite/PG | 当前部分数据命令的过渡状态 | 不允许；数据面写元数据会破坏幂等和权限边界 |
| L1 | 只读 SQLite/PG，不写 | 单机、兼容期 | 连接/凭据扩散、元数据竞争、schema 耦合、长任务快照一致性 |
| L2 | 只读不可变 plan（TSV/JSON），不访问 DB | 目标 | 需要 planner 和 plan 版本管理 |
| L3 | 通过队列/对象存储接收 plan，结果写回队列 | 分布式生产 | 需要额外基础设施 |

结论：

- **数据操作可以不写元数据**，这是硬要求。
- **数据操作只读数据库可以作为过渡**，适合单机或兼容入口；必须使用只读连接/只读账号，任务开始时取一致快照，不允许在任务中更新元数据。
- **更好的可扩展性来自数据操作完全不读 DB**：由元数据面 planner 读取 DB，生成一次性 plan；数据 worker 只读 plan 和 shard 文件，输出结果；元数据面再 import。
- 数据操作仍然需要“元数据输入”，但输入是 plan，不是数据库连接。plan 至少包含 `arcset_id`、plan ID/版本、shard 路径、大小、类型、stripe/pos、期望 checksum、输出路径。
- 百 GB 操作可能持续数小时；plan 快照可以避免任务中途元数据变化导致路径漂移。结果 import 时校验 plan ID，拒绝过期结果。
- 不读 DB 的数据 worker 不需要 PG 凭据，便于横向扩容、离线重放、故障重试和单元测试。

### 2.2 预置 shard 的状态

推荐不新增 schema 状态，只使用 `planned` / `packed`；不引入 `packing` / `failed`：

```text
dataset create
  -> planned
dataset add-replica（可选，登记预置文件路径）
  -> planned
shard preload（数据面计算 checksum + 生成 TSV）
  -> 此时仍不是 packed
dataset import-shard（元数据面消费 TSV）
  -> packed + checksum + 副本
```

`packed` 只表示 checksum 已采集并写入元数据。`arcset import-data-shard` 只接受 `packed`，避免把未计算 checksum 的 shard 带入 EC；checksum 未完成时 shard 仍是 `planned`，由数据面重跑，不新增 `packing` 状态。

`preload` 不复制文件；预置 shard 路径与 shard root 在同一文件系统时可用硬链接。200 GB 文件拆成两个 100 GB shard 的场景不能直接硬链接，需要预先生成两个 shard 文件，或仍走 `shard pack`。

### 2.3 `stripe validate` 的拆分（历史设想）

旧的整 arcset `validate --stage=all` 同时做元数据检查和数据校验，不是一个单一数据操作；2026-12-06 起已收敛为 stripe 级 DATA checksum，EC 校验移到恢复流水线。旧的拆分设想保留如下，未实现：

1. **`arcset validate-plan`（元数据）**
   - 检查 arcset 状态、shard 数量、stripe/pos、partition、副本可用性。
   - 检查期望文件大小、checksum 是否存在。
   - 输出验证计划 TSV：逻辑路径、物理路径、类型、大小、期望 checksum、stripe/pos。
   - 不读取 shard 内容。
2. **`shard verify --plan`（数据面）**
   - 只读计划中的文件。
   - DATA：校验 BLAKE3 checksum。
   - EC：校验 BLAKE3 checksum；PAD：校验存在性和大小=0；不做 RS 校验。RS 只用于编码和恢复。
   - 输出验证结果 TSV；不写 SQLite/PG。
   - 可按 stripe/group 分片，交给多个 worker 或实例。
3. **`arcset import-validation`（元数据）**
   - 消费结果 TSV，更新 `health`、`status`、`last_check`。
   - 不读取 shard 内容。

性能测试中的“校验”只统计数据面执行；元数据操作单独记录，不混入校验吞吐。当前 `stripe validate` 对单个 stripe 既查 PG 又读该 stripe 的 DATA；全量编排由外部按 stripe 循环。

## 3. `shardio` 抽象

新增 `internal/shardio`，统一所有百 GB 级数据面 I/O。不要把 pack、ec、recover、preload 各写一套读写循环。

P0 只实现最小集合：bin 打包双路径、分块 Reader/Writer、HashWriter、BufferPool、AtomicWriter。`Profile`、`Pipeline`、`DeviceProfile`、`Metrics` 是后续扩展。

| 组件 | P0 职责 |
|---|---|
| `PackBin` | bin 打包入口；按 `Mode` 分发 `legacy` / `stream` |
| `Reader` | 按 chunk `ReadAt`，使用 `int64` 偏移；固定 8 MiB |
| `Writer` | 按 chunk 顺序写；复用 buffer |
| `HashWriter` | 写的同时更新 BLAKE3-256；每个输出 shard 一个 hasher；并发输出用 serial-hash 模式 |
| `BufferPool` | 固定大小 chunk buffer 复用，禁止每个 chunk 重新分配 |
| `AtomicWriter` | `.tmp` + `fsync` + `rename`；写时 checksum |
| `Profile` / `Pipeline` / `DeviceProfile` / `Metrics` | 后续目标，不进入 P0 |

P0 不单独暴露 `Reader`/`Writer` 类型；顺序读用 `CopyRange`，整文件 hash 用 `HashFile`，输出用 `AtomicWriter`。

数据流：

```text
shard pack:
  source Reader -> Writer + HashWriter

shard preload:
  existing shard Reader -> HashWriter（不写数据文件）

stripe ec:
  k 个 DATA Reader -> RS encode -> m 个 EC Writer + m 个 HashWriter

stripe recover:
  k 个存活 Reader -> reconstruct -> 缺失位置 Writer + HashWriter

shard unpack:
  shard Reader -> segment Writer（压缩时插入流式解压）

shard copy:
  Reader -> Writer + HashWriter（校验通过后 rename）
```

## 4. checksum 规则

- checksum 的对象是**最终写入文件的字节**。
- `shard pack`：shard 文件字节；压缩 shard 计算压缩后的字节。
- `stripe ec`：每个 EC 文件的实际字节，包含 padding。
- `stripe recover`：恢复出的文件字节；和期望值比较通过后再 rename。
- `shard preload`：已有 shard 文件字节；manifest 中的 checksum 可用于比对，但按本设计仍应独立重算。
- `shard copy`：目标文件字节；拷贝时同步计算，和期望 checksum 一致后才 rename。
- `shard unpack`：解包结果不计算 checksum；输出正确性由 shard 元数据和压缩流校验保证。
- `stripe validate`：只校验单 stripe 的 DATA checksum；不读 EC，不做 RS。EC checksum 在恢复流水线中用 `shard verify --checksum` 校验。
- `dataset create`、`mark-built` 不计算 checksum；`import-shard` 只接收数据面 TSV 中的 checksum。

写完后重新读文件算 checksum 是不可接受的：它把 100 GB 操作变成 200 GB I/O。哈希必须在写路径上完成。

## 5. 同步、异步与并发

### 5.1 默认：有界并发 + 同步 `pread`/`pwrite`

第一阶段不引入 `io_uring`：

- Go 的 `ReadAt`/`WriteAt` 是同步系统调用；用固定 worker pool 并发，不为每个 chunk 创建 goroutine。
- 机械盘 RAID：每个 shard 一个顺序 reader，但总 outstanding 控制在 2–3 个 chunk；不要同时开 8 个 reader；chunk 4–16 MiB。8 个 DATA shard 是逻辑数量，不等于 8 个并发 I/O。
- SATA SSD：每 shard 2–4 个 outstanding read；chunk 4–8 MiB。
- NVMe：每 shard 4–16 个 outstanding read；chunk 2–8 MiB；CPU/RS 可能先饱和。
- 所有队列有上限；队列满时 reader 阻塞，形成背压。

### 5.2 可选：`io_uring`

只有满足以下条件才引入：

- NVMe 测试显示磁盘队列未跑满；
- 同步 worker 的线程/上下文切换成为瓶颈；
- 当前 chunk pipeline 已经能稳定跑满 CPU 或磁盘。

`io_uring` 需要固定 buffer、对齐和完成队列管理，复杂度高；机械盘 RAID 不应优先使用。

### 5.3 `O_DIRECT`

`O_DIRECT` 只作为基准选项，不作为默认：

- 绕过 page cache，避免 219 GiB 内存把测试结果变成热缓存；
- 需要按块大小对齐 buffer；
- 可能降低小 I/O 吞吐；适合 NVMe/大块顺序 I/O 的对比测试。

### 5.4 哈希并行

BLAKE3 是 Merkle 树哈希，库在单次 `Write` 足够大（大于约 64 KiB）时会自动多核并行；单文件不再受 SHA-256 的“串行链”限制。并行有两个维度：

- **单文件内部**：BLAKE3 自动做树并行；文件级哈希统一使用 8 MiB 读块（`shardio.HashFile`），避免 `io.Copy` 默认 32 KiB 退化为单线程。
- **多个输出**：`stripe ec` 的 m 个 EC 输出、`shard preload` 的多个 shard 可以并发；但 EC 的 m 个 writer 本身已经并发，不能再让每个 BLAKE3 hasher 各开一个 worker 池。

EC 并行输出使用 `shardio.NewAtomicWriterSerialHash`，把 BLAKE3 的输入切成 64 KiB 小块，避免 m × GOMAXPROCS 超订；单输出路径（pack/preload/copy/recover）使用默认并行 hasher。并发度仍由 `GOMAXPROCS` 和作业层控制，不引入 per-hasher worker 参数。

5GB 预检（2026-12-05，SHA-256 历史基线）：

- stream EC 生成默认 541.7s，legacy 257.5s，慢 2.10x；1 核为 563.2s 对 289.4s，慢 1.95x。
- 两种模式的 EC 输出约 19.9GB；按额外 wall 时间折算，写时 SHA-256 约 70MB/s。
- stream 默认 24 核相对 1 核只快约 4%，说明当前 4 个 EC 输出的 checksum 实际串行执行。
- dcu 的 Xeon E5-2620 v2 不支持 SHA-NI/AVX2；单线程 SHA-256 约 70MB/s，和上述差值一致。
- 旧 RS validate 仍走旧路径，两模式基本一致；recover 只写 1 个输出，慢 4%–7%。

BLAKE3 上线后，上述 SHA-256 数字只作历史对照；目标硬件必须用 BLAKE3 重新实测，重点观察 EC 并行 writer 的 CPU 是否被 serial-hash 模式压住。

#### 5.4.1 P1 目标

- 默认并发下把 5GB `stream` gen 从约 542s 降到 **300–340s**；P1a 若不足，再做 P1b 到 260–300s。
- 输出字节、EC checksum、恢复 checksum 与 legacy 一致。
- 保持 `.tmp + fsync + rename`；任一输出失败不发布。
- 内存不高于 legacy；P1a 保持当前约 130MiB，P1b 预计约 165MiB。
- `GOMAXPROCS=1` 时走串行路径，不退化。
- 不改 CLI 参数、不改 RS 编码、不改 validate。

#### 5.4.2 P1a：m 个输出并行写 + hash（先做）

保持 `EncodeStripeStreamingHashed` 签名不变，内部改为“一个输出一个 worker”：

```text
main:
  read k DATA chunks
  enc.Encode(bufs)
  dispatch EC[0..m-1] chunks
  wait for this chunk

worker i:
  AtomicWriter[i].Write(chunk)   // 写文件并更新该输出的 checksum
```

约束：

- 每个 worker 独占一个 `AtomicWriter`；同一个 writer 不会并发写，不需要加锁。`AtomicWriter.Write` 内部已经同时完成写文件和 checksum；并行输出使用 serial-hash 模式，不能再额外调用一次 `HashWriter.Write`。
- `GOMAXPROCS > 1` 时启动 m 个 worker；`GOMAXPROCS == 1` 或 `m == 1` 时走当前串行路径。m 最大 6，不需要通用线程池。
- P1a 每 chunk 等所有 worker 完成后再读下一个 chunk；使用现有 `(k+m) × chunk` buffer，不增加 EC 输出 buffer。
- worker 出错时不能提前退出，否则 main 可能阻塞在发送；worker 应记录首个错误并继续排空 jobs，且每个 job 都必须发出完成信号（即使失败），否则 barrier 会死锁。main 在 barrier 处检查错误，停止后续 chunk。
- 全部 chunk 完成后关闭 jobs；worker 执行 `SyncClose`；main 收集 checksum、检查错误，再统一 `Commit`。错误路径统一 `Abort`，不发布部分输出。
- 有期望 checksum 的路径（recover）仍要在 `Commit` 前全部比较通过；P1 不改变该语义。

预期：5GB 默认 gen 约为 `legacy 257.5s + 单输出 hash 约 71s ≈ 330s`，比当前 542s 降低约 39%；1 核不变。P1a 仍可能比 legacy 慢约 25%–30%，这是串行读/编码与 hash 未重叠的部分。

2026-12-05 5GB 实测：P1a 默认 gen **299.2s**（旧 stream 541.7s，legacy 257.5s），默认 CPU **161.3%**，RSS 130.7MiB；1 核 gen 526.6s。25GB 实测默认 gen **1485.3s**（旧 stream 2724.5s，legacy 1327.4s），相对 legacy 慢 11.9%；5GB 按 5 倍折算 1496s，线性扩展良好。P1a 已达成目标，P1b 暂不触发。详见 [ec-benchmark.md 8.0.1/8.0.2](ec-benchmark.md#801-p1a-并行-hash-5gb-实测2026-12-05dcu)。

#### 5.4.3 P1b：一 chunk 读/编码与 hash 重叠（条件触发）

只有 P1a 实测仍高于 340s，或相对 legacy 慢超过 30% 时才做：

```text
main:     read/encode chunk N+1
workers:  write/hash chunk N
```

- 需要两组 EC 输出 buffer：主 goroutine 编码下一 chunk 时，上一 chunk 的 m 个输出仍在 worker 中。
- 每个输出组维护完成计数；m 个 worker 全部完成后，该组才回到 free set。
- 内存从 `(k+m) × 8MiB` 增至 `(k+2m) × 8MiB`；m=4 时约增加 32MiB，预计 RSS 约 165MiB，仍低于 legacy 的 243MiB。
- 主 goroutine 只在没有空闲输出 buffer 时等待，不设无限队列；队列深度固定为 1。
- 1 核仍走串行路径；P1b 只对多核默认并发有意义。

#### 5.4.4 风险与不采用的方案

- **HDD 并发写风险**：P1a 会让 m 个 EC 输出同时写，而 legacy 是每 chunk 顺序写 4 个文件。若实测读带宽明显下降，先测 worker 数 2–3 或写串行化；不直接引入 io_uring。
- **不采用“生成完再读文件算 checksum”**：会把 EC 输出再读一遍，100GB 级操作 I/O 翻倍，也违背写时 checksum。
- **不采用“外层把一个文件拆成多个 hasher”**：BLAKE3 已在库内做树并行，外层再拆会破坏单 hasher 生命周期，也不会提高吞吐。
- **暂不引入通用 `shardio` 并行 writer 抽象**：P1 只服务 `stripe ec`；等 `stripe recover` 多输出或 pack 多输出出现明确需求再抽象。
- **不引入 per-hasher worker 参数**：BLAKE3 的并发由库内 `GOMAXPROCS` 控制；EC 多 writer 通过 serial-hash 模式避免超订。

#### 5.4.5 验收

- 单元测试：现有 `TestEncodeStripeStreamingHashedMatchesLegacy` 在 `GOMAXPROCS=1` 和默认下都通过；增加 k=8/m=4 的小数据用例，覆盖非整 chunk 和长短不一的数据文件。
- `go test -race ./internal/ec ./internal/shardio`。
- 5GB：stream gen 默认进入 300–340s；1 核不慢于当前 563s 的 2%；RSS 不超过 legacy；恢复 checksum 与 manifest 一致。
- 记录 P1a 的 CPU%（应明显超过 100%，证明多个 hasher 在并行）、读/写带宽和峰值 RSS；若 CPU 没有上升，说明 worker 没有真正并行，先查调度或 GOMAXPROCS。
- 25GB：5GB 达标后再跑；P1a 预期从 2724.5s 降到约 1670s，P1b 接近 1350–1450s。
- 若 P1a 未达到目标，先记录实际瓶颈（CPU、读带宽、写带宽）再决定 P1b 或其他调整，不直接堆并发。

## 6. 设备探测与默认 profile（后续目标，当前固定 8 MiB/同步 I/O）

`shardio` 只做保守探测，不做复杂自动调参：

- `/sys/block/<dev>/queue/rotational`
- `/sys/block/<dev>/queue/write_cache`
- `/sys/block/<dev>/queue/scheduler`
- `/sys/block/<dev>/queue/nr_requests`
- `/sys/block/<dev>/queue/optimal_io_size`
- `/sys/block/<dev>/queue/physical_block_size`
- 设备名/模型（NVMe、HDD、RAID 控制器）
- `/proc/mdstat`、`lspci` 中的 RAID 控制器信息

| profile | 典型设备 | chunk | 读并发 | 写并发 | 默认引擎 |
|---|---|---:|---:|---:|---|
| `hdd-raid` | 机械盘 RAID | 8–16 MiB | 1 / shard | 1 / 输出 | 同步 |
| `ssd` | SATA/SAS SSD | 4–8 MiB | 2–4 / shard | 1–2 / 输出 | 同步 |
| `nvme` | NVMe | 2–8 MiB | 4–16 / shard | 2–4 / 输出 | 同步，后续可 io_uring |

必须允许显式覆盖：

```text
--io-profile=auto|hdd-raid|ssd|nvme
--io-engine=sync|uring
--chunk-size=...
--read-workers=...
--write-workers=...
--direct-io=...
```

自动探测只给默认值，不作为正确性依赖；RAID 级别、条带宽度、控制器缓存仍需人工记录。

### 6.1 HDD/RAID 与 NVMe 的 I/O 模型差异

机械盘 RAID：

- 寻道和旋转延迟显著；多个 shard 并发读可能增加寻道。
- 控制器写缓存会吸收写入，`write back` 下“写完”不等于落盘。
- 大顺序 I/O、较低队列深度通常更稳；并发过高可能降低总吞吐。
- 同时读写流数量建议从 **2–3 个并发流**开始实测，不要直接按 CPU 核数放大；HDD RAID 的 RAID 级别、条带宽度、缓存和实际盘数未知，必须用 1/2/3/4 流对比确定拐点。
- `shard pack` 天然是“一个读流 + 一个写流”；`stripe ec` 不是简单同时开 k 个 reader，而是按 2–3 个 outstanding chunk 读取，凑齐 k 个后编码，再写 m 个 EC 输出；不要直接把 `k+m` 当作 HDD 并发数。
- 恢复读取 8 个 shard 时，读放大和寻道是主要成本；可以先测“每个 shard 单流、有限并发”，再测更深的 pipeline。

NVMe：

- 无寻道，高 IOPS、高带宽、低延迟；深队列更有价值。
- 瓶颈更容易转到 RS 计算、BLAKE3、内存带宽和 CPU。
- 多 stripe/多实例、较小 chunk、较高队列深度可能更优。
- `io_uring`、多 outstanding read 更值得测试。

## 7. 内存与背压

内存预算按最坏情况估算：

```text
pack:     readDepth × chunk + writeDepth × chunk
preload:  filesParallel × chunk
ec:       k × chunk × readDepth
          + (k+m) × chunk
          + m × chunk × writeDepth
recover:  k × chunk × readDepth
          + outputs × chunk × writeDepth
```

要求：

- buffer 从固定池分配，不在 chunk 循环中 `make`。
- 队列深度固定，不能无限堆积。
- 每实例有内存上限；多实例按 `(k+m) × chunk × 队列深度` 叠加。
- 不用 `io.ReadAll`、`os.ReadFile`、`make([]byte, fileSize)`。
- 所有 offset/size 使用 `int64`，避免 32 位溢出。

## 8. `/dev/shm` 与 tmpfs

不纳入设计：

- 100 GB 级 shard/EC 输出不能放 `/dev/shm`；会占用 RAM、增加一次内存拷贝，并挤压 page cache/Go heap。
- 多实例下更容易 OOM；直接写目标文件更简单、更可预测。
- 只允许 metadata/TSV、进度文件等小体积控制文件使用 tmpfs；这不是性能优化项。
- 不做有界 tmpfs staging 作为 shard 数据路径。

## 9. 原子性、错误处理和指标

- 所有输出先写 `.tmp`；checksum 计算完成后 `fsync`，再 rename。
- `recover` 必须 checksum 与期望值一致后才 rename；失败保留或删除 `.tmp`。
- `stripe ec` 的每个 EC 输出单独 `.tmp`，全部成功后再发布；失败清理。
- `preload` 不写数据文件，只写 TSV；失败不改变 `packed` 状态。
- 结构化输出建议增加：
  - `--metrics-json`：阶段耗时、字节数、checksum、队列深度、峰值 RSS。
  - `--progress`：已处理字节/当前 stripe/预计剩余。
  - `--quiet`：脚本模式。

## 10. 基准扩展

当前 `examples/ec-bench` 测 EC 生成/校验/恢复。后续可增加：

- `examples/pack-bench`：测 `shard pack` 的流式读取、checksum、压缩和写入。
- `examples/recover-bench`：测不同 k+m、不同缺失位置、不同 chunk/worker 的恢复。
- 共享 `shardio` profile，但基准脚本独立；不要把所有操作塞进一个脚本。

测试原则不变：

- 一次只改变一个因素；
- 每个场景只选一个代表档位；
- 没有 ≥10% 收益就停止扩展；
- 不铺全 k+m、全磁盘、全核数、全实例矩阵。

## 11. 实施阶段

**P0：先解决百 GB 级正确性和内存**

1. 新增 `internal/shardio`：bin 的 `legacy` / `stream` 双路径、分块 Reader/Writer、HashWriter、BufferPool、AtomicWriter；旧 `makeBin` 逻辑嵌入 `shardio`。
2. `shard pack` 的 bin 路径委托 `shardio.PackBin`；`legacy` 复现旧行为，`stream` 流式读写和同步 checksum；tar/iso 保持原实现。
3. `stripe ec` 为每个 EC 输出同步计算 checksum，写入 metadata；旧编码路径保留为 `legacy`。
4. `stripe recover` 为恢复输出同步计算 checksum，删除写完后的二次读取；旧恢复路径保留为 `legacy`。
5. 新增 `shard preload`：独立流式 hash + metadata TSV；支持预置 shard 注册。
6. `dataset create` 在 `stream` 下去掉源文件 checksum；`mark-built` 在 `stream` 下只做元数据检查；`legacy` 保留旧行为。
7. `run-case.sh` 支持 `--io-mode` 和 preload 模式；25/50/100 GB 用 preload，200 GB 用流式 pack。

**P0.5：unpack 和 copy 去整文件内存**

8. `shard unpack`：bin 按 segment 流式读、流式写；segment 压缩流式解压；shard 压缩先解压到临时文件；tar/iso 保持传统实现。
9. `shard copy`：8 MiB 分块拷贝，写时 checksum，`.tmp + fsync + rename`；保留 `legacy` 的整体拷贝路径。
10. FUSE 随机读不纳入 P0.5；后续单独设计 `ReaderAt`/句柄缓存和压缩 segment 的有界解压。

**P1：基线完成后再考虑**

11. 增加 chunk/worker/metrics/progress 参数。
12. 参数化 k+m、chunk、worker。
13. `stripe validate` 拆成 `validate-plan`、`shard verify --plan`、`import-validation`。

**P2：未来扩展**

14. `shard pack`、`stripe ec`、`stripe recover` 的 `--plan` 模式和 L2/L3 边界。
15. `io_uring`、`O_DIRECT`、HDD/SSD/NVMe profile 自动选择。
16. 多实例内存预算、实例数、队列隔离。
17. `pack-bench`、`recover-bench`。

## 12. 待决问题

- `shard preload` 已定为 `packfs shard` 子命令；测试脚本只负责准备硬链接和调用。
- 预置 shard 只使用 `planned` / `packed`，不新增 `registered`；不引入 `packing`。checksum 未完成时保持 `planned`，由数据面重跑。
- `io_uring` 是否值得引入，取决于 NVMe 实测；不在第一版默认依赖。
- `O_DIRECT` 是否只作为基准选项，不进入生产默认？
- 设备探测只做 profile 默认值，还是允许运行时根据队列/CPU 反馈调整？
- plan/result 文件何时引入：单节点多实例前，还是分布式阶段？
