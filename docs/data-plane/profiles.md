# 数据面 Profile

> 状态：初稿，只覆盖当前已有数据和明确目标。
> 范围：HDD RAID 为当前基线；HDD JBOD、NVMe 只写条件性方向，不作为已实现能力。
> 关联：[workloads.md](workloads.md)、[execution.md](execution.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)。

本文是决策表，不是通用调参框架。目标是把当前硬件上的操作选择固定下来，避免每个操作各自猜参数。

## 1. 当前 Profile

### 1.1 HDD RAID（当前基线）

适用：dcu 单节点、机械盘 RAID、8+4、单实例、25GB 级 shard。

| 操作 | 并发流 | chunk | 缓存 | 计算 | 关键约束 |
|---|---:|---:|---|---|---|
| preload | 每 shard 1 路；多 shard 最多 2–3 路 | 8MiB | 顺序读，不依赖复用 | 每 shard 1 条 SHA 链 | 同文件系统硬链接；不要整 shard 入内存 |
| EC gen | `k+m=12` | 8MiB | 可 buffered；不依赖复用 | RS + m 路 EC SHA；P1a | 不叠加第二个 gen 实例 |
| validate 小工作集 | 两阶段：k 路，再 k+m 路 | 8MiB | 依赖 page cache | DATA SHA + RS verify | 两阶段之间不要 drop cache |
| validate 大工作集 | 去重读：k+m 路 | 64MiB | 不依赖缓存，倾向 `O_DIRECT` | DATA SHA + RS verify | 25GB 上仍慢于两阶段，不能直接套用 |
| recover | 最小 survivor：k 读 + 1 写 | 8MiB | 不依赖缓存 | RS reconstruct + 1 路 SHA | `target=data`；不做全 stripe 二次校验 |

当前校准值（25GB、默认并发）：

- gen：1485s，聚合约 201MB/s。
- validate 两阶段：2270s，磁盘约 137MB/s。
- validate 去重 64MiB：2977s，磁盘约 100MB/s。
- recover：1523s，聚合约 196MB/s；最小 survivor 待测。

选择规则：

1. `validate` 的工作集能放进有效 page cache 时，优先两阶段；放不进时再去重。
2. 25GB 当前选两阶段；50GB/100GB 必须实测后再改默认。
3. `recover` 固定最小 survivor；`target=all` 只用于确有多个缺失输出的场景。
4. HDD RAID 上单实例、单操作；不要靠多实例提高聚合吞吐。
5. 没有包络数据，不改 chunk 和并发默认值。

### 1.2 HDD JBOD（条件目标）

适用：多块独立 HDD、每块盘独立挂载或可寻址、需要利用多盘聚合带宽。

| 操作 | 并发流 | chunk | 缓存 | 计算 | 前提 |
|---|---:|---:|---|---|---|
| preload | 每盘 1 路 | 8–16MiB | 顺序读 | 每 shard 1 条 SHA 链 | 跨盘硬链接不可用，实际是 copy |
| EC gen | `k+m` 路，按盘分布 | 8–16MiB | 倾向 `O_DIRECT` | RS + m 路 SHA，CPU 池 | 设备级 placement |
| validate | 去重读，`k+m` 路按盘分布 | 16–64MiB | 不依赖缓存，`O_DIRECT` | SHA + RS worker | 同一 stripe 的 shard 分散到不同盘 |
| recover | `k+1` 路，按盘分布 | 8–16MiB | 不依赖缓存 | RS + 1 路 SHA | survivor 分散，避免同盘 |

关键判断：

- 单流 preload/copy 仍受单盘限制，JBOD 不会让单文件变快。
- 多盘并行后，SHA/RS 可能先饱和；必须测 CPU 包络。
- 没有 placement 的 JBOD 不是有效 profile；只会把多盘退化成一块大盘。
- 元数据必须放在可靠存储，不和临时 shard 混放。

### 1.3 NVMe（后续）

适用：NVMe RAID/JBOD、CPU 有 SHA-NI/AVX、内存带宽足够。

| 操作 | 并发 | chunk | I/O | 计算 |
|---|---|---:|---|---|
| preload | 多流异步 | 1–8MiB | `io_uring`/异步、`O_DIRECT` | SHA-NI，多 shard 并行 |
| EC gen | 多 chunk/stripe | 1–8MiB | 深队列 | RS + m 路 SHA，多 worker |
| validate | 去重读，多 worker | 1–8MiB | 深队列 | SHA + RS 并行 |
| recover | 多流异步 | 1–8MiB | 深队列 | RS + 1 路 SHA |

NVMe 不能复用 HDD 的“少流、大块”结论；当前没有实测数据，不写具体默认值。

## 2. Profile 选择

当前阶段只支持手工选择：

```text
--io-profile=hdd-raid | hdd-jbod | nvme
```

约束：

- 先作为 benchmark/运维参数，不进入自动探测。
- 没有对应硬件和包络数据，不实现该 profile 的参数。
- 单操作可以用 `--ec-chunk-size`、validate 读法覆盖 profile 默认值。
- 自动选择只在包络和操作模型稳定后考虑，且只做简单阈值，不做代价模型。

## 3. 资源预算

### 内存

```text
buffer ≈ (k+m) × chunk × stages
```

- HDD RAID、8MiB、12 shard：单层约 96MiB。
- 去重读 64MiB：单层约 768MiB；实测 RSS 约 2.3GB，必须复用 buffer。
- 多实例时按实例数叠加；HDD RAID 不建议多实例。

### CPU

- 给内核块层/中断留 1–2 个核。
- SHA/RS worker 不超过 `CPU 核数 - 1`；HDD 上更少。
- 单文件 SHA 不能拆链；不要为单输出操作增加无意义 worker。

### page cache

- `C_eff` 是有效预算，不是机器总内存；当前 25GB 校准约 185GB。
- 两阶段 validate 依赖 `C_eff`；去重读不依赖。
- 生产环境有其他负载时，`C_eff` 会下降，不能把 25GB 结论直接外推。

## 4. 验收

每个 profile/操作至少满足：

- 有效带宽 / 包络带宽 ≥ 80%。
- 峰值 RSS 在预算内。
- 读/写顺序性没有明显退化；`rchar` 与 `read_bytes` 的差异可解释。
- 计算利用率可观测；没有长期 100% 的 SHA/RS 饥饿。
- 输出 SHA/恢复 SHA 一致。

未达到时先查：

1. 字节是否可减少（recover survivor、validate 读法、重复 SHA）。
2. 流水线是否有气泡（队列、buffer、writer）。
3. 计算是否成为瓶颈（SHA/RS、CPU 核数、SHA-NI）。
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

## 6. 当前优先级

1. 补 HDD RAID 1/2/4/8/12 路读写和混合包络。
2. 实现并测试 recover 最小 survivor。
3. 补 50GB/100GB validate 两阶段 vs 去重读，确定交叉点。
4. 补 pack/copy/unpack/preload 基线。
5. 再决定是否做 JBOD placement 和 NVMe profile。

在以上数据出来之前，不改默认参数，不增加新抽象。
