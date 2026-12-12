# 数据面 Profile

> 状态：初稿，只覆盖当前已有数据和明确目标。
> 范围：HDD RAID 为当前基线；HDD JBOD、NVMe 只写条件性方向，不作为已实现能力。
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256；validate 的 DATA 校验改为 BLAKE3 checksum。
> 关联：[workloads.md](workloads.md)、[execution.md](execution.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/validate.md](../design/validate.md)。

本文是决策表，不是通用调参框架。目标是把当前硬件上的操作选择固定下来，避免每个操作各自猜参数。

> 2026-12-06：validate 行为 checksum-only stripe 级 DATA 校验；旧 RS validate 的实测值标注为历史。

## 1. 当前 Profile

### 1.1 HDD RAID（当前基线）

适用：dcu 单节点、机械盘 RAID、8+4、单实例、25GB 级 shard。

| 操作 | 并发流 | chunk | 缓存 | 计算 | 关键约束 |
|---|---:|---:|---|---|---|
| preload | 每 shard 1 路；多 shard 最多 2–3 路 | 8MiB | 顺序读，不依赖复用 | 每 shard 1 条 checksum 链 | 同文件系统硬链接；不要整 shard 入内存 |
| EC gen | `k+m=12` | 8MiB | 可 buffered；不依赖复用 | RS + m 路 EC checksum；P1a | 不叠加第二个 gen 实例 |
| validate | 每 stripe k 个 DATA，2–3 路 | 8MiB | 不依赖跨 shard 缓存 | DATA BLAKE3 checksum | 不读 EC、不做 RS；失败返回 shard 数量 |
| recover | 最小 survivor：k 读 + 1 写 | 8MiB；NVMe 可 64MiB | 不依赖缓存 | RS reconstruct + 1 路 checksum | `target=data`；不做全 stripe 二次校验 |

当前校准值（25GB、默认并发）：

- gen：1485s，聚合约 201MB/s。
- validate 旧 RS 两阶段（历史）：2270s，磁盘约 137MB/s。
- validate 旧 RS 去重 64MiB（历史）：2977s，磁盘约 100MB/s。
- validate 新设计：每个 stripe 只读 DATA；8+4、100GB/shard 为 800GB，不读 EC。EC 仅在恢复且 DATA < k 时按需读。
- recover：旧实现 1523s；最小 survivor 串行 1273.7s；并行 reader 8MiB 1039.6s，64MiB 1013.2s，读写合计约 220MB/s，为 8:1 包络的 71.6%。64MiB + 队列深度 2 为 993.8s，仅再快 1.9%，未保留。
- p419 NVMe recover 64MiB：33.0s，读写合计约 6.73GB/s，为 8:1 包络的 53.5%；8MiB 约 38.9s；队列深度 2 无稳定收益。

包络（2026-12-06，8MiB，详见 [benchmark.md](benchmark.md#23-硬件-io-包络2026-12-06)）：

- 读 1/2/4/8/12 路：513/372/326/314/356MB/s。
- 写 1/2/4/8/12 路：523/485/475/423/401MB/s。
- EC gen 2:1、12 路：279MB/s；recover 8:1、9 路：308MB/s。
- 2 读 + 2 写、1:1、8MiB 是病态点 114MB/s；16MiB 起恢复，64MiB 约 400MB/s。2 路 copy 需 ≥16MiB，或改 1/3 路。

选择规则：

1. `stripe validate` 只做单 stripe 的 DATA checksum；不读 EC，不做 RS；`--group` 缺省 0，`--stripe-seq` 必填。
2. 每个 DATA shard 只读一次；不依赖 page cache 复用，也不存在两阶段/去重读的交叉点。
3. DATA 失败后，恢复流水线按需取 EC，用 `shard verify --checksum` 校验，集齐 k 个 survivor 后恢复。
3. `recover` 25GB 按最小 survivor + 并行 reader；HDD 保持 8MiB（64MiB 仅 +2.5%），NVMe 用 64MiB（约 +14%）。双缓冲/队列深度 2 无稳定收益，已回退。`target=all` 只用于确有多个缺失输出的场景。
4. HDD RAID 上单实例、单操作；不要靠多实例提高聚合吞吐。
5. 包络已测；改 chunk 和并发默认值前先对照 [benchmark.md](benchmark.md)，不用单点峰值代替。

### 1.2 HDD JBOD（条件目标）

适用：多块独立 HDD、每块盘独立挂载或可寻址、需要利用多盘聚合带宽。

| 操作 | 并发流 | chunk | 缓存 | 计算 | 前提 |
|---|---:|---:|---|---|---|
| preload | 每盘 1 路 | 8–16MiB | 顺序读 | 每 shard 1 条 checksum 链 | 跨盘硬链接不可用，实际是 copy |
| EC gen | `k+m` 路，按盘分布 | 8–16MiB | 倾向 `O_DIRECT` | RS + m 路 checksum，CPU 池 | 设备级 placement |
| validate | 每 stripe k 个 DATA，每盘 1 路 | 8–16MiB | 不依赖跨 shard 缓存 | DATA BLAKE3 checksum | 不读 EC；同一 stripe 的 DATA 分散到不同盘 |
| recover | `k+1` 路，按盘分布 | 8–16MiB | 不依赖缓存 | RS + 1 路 checksum | survivor 分散，避免同盘 |

关键判断：

- 单流 preload/copy 仍受单盘限制，JBOD 不会让单文件变快。
- 多盘并行后，checksum/RS 可能先饱和；必须测 CPU 包络。
- 没有 placement 的 JBOD 不是有效 profile；只会把多盘退化成一块大盘。
- 元数据必须放在可靠存储，不和临时 shard 混放。

### 1.3 NVMe（后续）

适用：NVMe RAID/JBOD、CPU 有 BLAKE3 加速能力、内存带宽足够。

| 操作 | 并发 | chunk | I/O | 计算 |
|---|---|---:|---|---|
| preload | 多流异步 | 1–8MiB | `io_uring`/异步、`O_DIRECT` | BLAKE3，多 shard 并行 |
| EC gen | 多 chunk/stripe | 1–8MiB | 深队列 | RS + m 路 checksum，多 worker |
| validate | 多 worker | 1–8MiB | 深队列 | DATA BLAKE3 checksum |
| recover | 多流异步 | 1–8MiB | 深队列 | RS + 1 路 checksum |

NVMe 不能复用 HDD 的“少流、大块”结论；当前没有实测数据，不写具体默认值。

## 2. Profile 选择

当前阶段只支持手工选择：

```text
--io-profile=hdd-raid | hdd-jbod | nvme
```

约束：

- 先作为 benchmark/运维参数，不进入自动探测。
- 没有对应硬件和包络数据，不实现该 profile 的参数。
- 单操作可以用 `--ec-chunk-size` 调整 `stripe ec` / `stripe recover`；validate 不再使用该参数，也没有读法切换。
- 自动选择只在包络和操作模型稳定后考虑，且只做简单阈值，不做代价模型。

## 3. 资源预算

### 内存

```text
buffer ≈ (k+m) × chunk × stages
```

- HDD RAID、8MiB、12 shard：单层约 96MiB。
- validate 8MiB、同时 2–3 个 shard：约 16–24MiB；buffer 必须复用。
- 多实例时按实例数叠加；HDD RAID 不建议多实例。

### CPU

- 给内核块层/中断留 1–2 个核。
- checksum/RS worker 不超过 `CPU 核数 - 1`；HDD 上更少。
- 单文件 checksum 由 BLAKE3 库内树并行；不要在外层拆 hasher，也不要为单输出操作增加 worker 池。

### page cache

- `C_eff` 是有效预算，不是机器总内存；旧的 25GB 校准约 185GB。
- validate 每个 shard 只读一次，不依赖跨 shard cache；`C_eff` 不再是 validate 读法的选择依据。
- 生产环境有其他负载时，`C_eff` 会下降，但只影响单次顺序读的缓存，不影响 validate 的字节模型。

## 4. 验收

每个 profile/操作至少满足：

- 有效带宽 / 包络带宽 ≥ 80%。
- 峰值 RSS 在预算内。
- 读/写顺序性没有明显退化；`rchar` 与 `read_bytes` 的差异可解释。
- 计算利用率可观测；没有长期 100% 的 checksum/RS 饥饿。
- 输出 checksum/恢复 checksum 一致。

未达到时先查：

1. 字节是否可减少（recover survivor、validate 每 shard 只读一次、重复 checksum）。
2. 流水线是否有气泡（队列、buffer、writer）。
3. 计算是否成为瓶颈（checksum/RS、CPU 核数、BLAKE3 并行）。
4. 拓扑是否匹配（RAID 平台、JBOD placement、NVMe 队列）。

## 5. 明确不做

为避免过度设计，当前不做：

- 通用自动调参引擎。
- 设备型号数据库、按盘型自动选参。
- 未测硬件的默认参数。
- 多实例自动编排。
- tmpfs 作为通用数据缓存。
- 网络 I/O profile；网络是否进入范围尚未确认。
- 为 4+2/8+2/8+6 预先写全套 profile；先做 25GB 最小对比。

## 6. 操作分类与优先级

| 档位 | 操作 | 频次 | 单次数据量 | 当前状态 | 优先级 |
|---|---|---|---|---|---|
| 核心 | EC gen | 每个 arcset | 读 `D`，写 `E` | 25GB 201MB/s，2:1 包络 72%；P1a 已完成，P1b 暂不触发 | P1（暂停） |
| 核心 | validate | 周期/发布前 | 读 `D` | stripe 级 DATA checksum；不读 EC | P2 |
| 核心 | pack | 每个 dataset | 读源，写 DATA | 未测；单 checksum 链约 190MB/s | P2 |
| 核心 | copy | 迁移/跨盘 | 读 `D`，写 `D` | 2R+2W/8MiB 病态 114MB/s；16MiB 起恢复 | P3 |
| 核心 | unpack | 恢复/出口 | 读 shard，写文件 | 未测；无 checksum，预计 I/O 主导 | P3 |
| 常见但便宜 | preload | 每个 dataset | 读 `D` 做 checksum | 同盘硬链接；跨盘归 copy | P4 |
| 低频/异常 | recover | 故障 | 读 `k`，写 1 | 25GB 64MiB 1013s，包络 71.6%，已停止调优 | P5 |
| 低频/异常 | fsck | 抽查/故障 | 读 `D+E` | 未测 | P5 |

当前执行顺序：

1. pack/unpack：按 P2.2 先补 25GB 单 shard 基线；pack 先确认单 checksum 链是否限制，unpack 先确认是否已接近顺序 I/O。
2. copy：验证 2 路 + 8MiB 病态点，确定 16MiB 或 1/3 路默认。
3. preload：只测同盘硬链接成本；跨盘 copy 并入 copy 基线。
4. validate：保持 stripe 级 DATA checksum；按 [validate.md](../design/validate.md) 只验证并发默认值，不恢复 RS 两阶段。
5. EC gen：P1a 已完成，P1b 暂不触发；没有新的瓶颈证据，不再追 85%。
6. recover：不再调优，保留正确性和 `target=all` 回归。
7. fsck、JBOD placement、NVMe 深队列后置。

在以上数据出来之前，不改默认参数，不增加新抽象。
