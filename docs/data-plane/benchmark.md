# 数据面加载与搬运基准

> 状态：初稿；validate 去重读、pack/unpack/copy 基准待执行；外部研究参考已补。
> 范围：从原始数据到 DATA shard 的准备、shard 搬运/解包，以及 validate/recover 的后续优化实验。
> 关联：[local-io.md](local-io.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/commands-db.md](../design/commands-db.md)。
> 原则：元数据面只记录，数据面计算；分块流式；单输出 SHA 不能拆段并行；先测瓶颈再优化。

## 1. “快速加载数据”的范围

本文把“快速加载数据”限定为以下数据面路径，不把 EC 编解码本身算入加载：

```text
原始数据
  -> dataset create        元数据计划；stream 不计算源文件 SHA
  -> shard pack            原始文件 -> DATA shard；写时 SHA
  或 shard preload         已有 shard -> 计划路径；只做流式 SHA
  -> dataset import-shard  只写元数据
  -> dataset mark-built    只检查状态/数量/存在性/大小

shard 已存在后：
  -> shard copy            复制/移动 shard；写时 SHA
  -> shard unpack          shard -> 原始文件；不计算 SHA
  -> shard verify/validate 读取 shard 做 SHA/RS 校验
  -> shard recover         读取 survivor，重建缺失 shard
```

EC 生成/校验/恢复的基线单独见 [ec-benchmark.md](ec-benchmark.md)，避免把 pack、copy、validate 和 EC 混成一个总耗时。

## 2. 已有工作与主要结论

### 2.1 已经实现的加载路径

| 路径 | 当前实现 | 状态 | 结论 |
|---|---|---|---|
| `dataset create` | stream 只做路径、大小、分组；legacy 保留源文件 SHA | P0 完成 | 元数据面不再读百 GB 数据；legacy 仅用于基线 |
| `dataset mark-built` | stream 只检查状态、数量、存在性、大小；legacy 全量重读 SHA | P0 完成 | 不再把构建完成变成第二次全量读 |
| `shard preload` | 硬链接已有 shard 到计划路径；单流式 SHA；输出 metadata TSV | P0 完成 | 25/50/100GB EC 测试用它隔离 pack；不是通用原始数据入口 |
| `shard pack` (bin) | stream 分块读、写 shard、写时 SHA；legacy 整 segment 读入内存 | P0 完成 | 代码和等价性测试已有；**没有独立性能数据** |
| `shard copy` | stream `CopyRange` + `AtomicWriter`；legacy `io.Copy` | P0.5 完成 | 只有功能测试；**没有性能数据** |
| `shard unpack` (bin) | stream 按 segment 写原始文件；不计算 SHA；legacy 整 shard 读入内存 | P0.5 完成 | 只有功能测试；**没有性能数据** |
| `shard validate` / `arcset validate` | 读取 DATA/EC 做 SHA/RS 校验 | 已有 | 应用层串行；DATA 被重复读取；**未做去重读优化** |
| `shard recover` | 读取 survivor，重建一个输出；写时 SHA | 已有 | 单输出、I/O 为主；**未做最小 survivor 选择** |

### 2.2 已有实测结论

EC P1a（5GB，8+4，机械盘 RAID）：

- 默认 gen 从旧 stream 的 541.7s 降到 **299.2s**，降低 44.8%。
- 相对 legacy 257.5s 只慢 16.2%；P1b 暂不触发。
- 默认 CPU 161.3%，峰值 RSS 130.7MiB；说明多 EC 输出 hash 已并行。
- 1 核 gen 526.6s，串行 SHA 仍是上限。
- 25GB P1a：默认 gen 1485.3s，旧 stream 2724.5s，legacy 1327.4s；5GB 按 5 倍折算 1496s，线性扩展良好。
- 恢复 SHA 与 manifest 一致。

validate/recover：

- validate 应用层没有并发；`validateData` 逐个 DATA 做 SHA，`validateEC` 逐个 stripe 做 RS 校验。
- 默认相对 1 核约 1.25–1.35x；`reedsolomon.Verify` 内部可能并行，但应用层仍是单流。
- validate 的主要问题是 DATA 被读两遍：
  - 5GB 逻辑读约 99GB，最小约 59.5GB。
  - 25GB 逻辑读约 496GB，最小约 297GB。
- recover 默认相对 1 核只有约 1.02–1.03x，基本是 I/O bound。
- recover 当前读取全部可用 survivor：
  - 5GB 读约 54.4GB，最小约 39.7GB。
  - 25GB 读约 298GB，最小约 198GB。

### 2.3 尚未回答的问题

- `pack`/`copy` 单文件 SHA 是否是主要瓶颈？还没有独立基准。
- `pack` 从大量小文件构建时，元数据和文件打开开销占多少？
- `copy` 多 shard 并行是否有收益？HDD RAID 可承受几个并发流？
- `unpack` 没有 SHA，是否已经接近磁盘上限？是否值得并行文件/segment？
- validate 合并 DATA SHA 与 RS 校验后，实际 wall 降低多少？
- recover 最小 survivor 选择是否对所有丢失类型都成立？
- 从原始数据到 EC 的端到端时间如何拆分？不能只报总时间。

## 3. 实验设计

### 3.1 两条独立实验线

**EC 线**：保持现有方式，用 preload 隔离 EC：

```text
已有 shard -> preload -> EC 生成/校验/恢复
```

**Build/data-plane 线**：从原始数据开始：

```text
raw source -> dataset create -> shard pack -> import-shard
           -> mark-built -> arcset append/import-data -> EC
```

两条线分开计时；端到端只在组件基准完成后做一次，不替代组件基准。

### 3.2 最小实验矩阵

| 实验 | 输入 | 操作 | 对比 | 目的 |
|---|---|---|---|---|
| pack-large | 8 × 5GB/25GB 原始大文件 | pack | stream/legacy，1 核/默认 | 吞吐、RSS、SHA 成本 |
| pack-small | 5GB、1 万级小文件 | dataset create + pack | stream | 文件数/元数据开销 |
| copy-single | 1 个 25GB shard | copy | stream/legacy | 单文件 copy 上限 |
| copy-multi | 8 个 25GB shard | copy | 串行；后续 2–3 并行 | 多 shard 并发收益 |
| unpack | 25GB bin shard | unpack | stream/legacy | 无 SHA 的 I/O 路径 |
| preload | 25GB shard | preload | 单流 hash | 单文件 SHA 基准 |
| validate-data | 5GB/25GB arcset | `--stage=data` | 1 核/默认 | DATA SHA 成本 |
| validate-ec | 5GB/25GB arcset | `--stage=ec` | 1 核/默认 | RS 校验成本 |
| validate-all | 5GB/25GB arcset | `--stage=all` | 去重读前后 | DATA 重复读成本 |
| recover | 5GB/25GB arcset | 丢 1 个 DATA | 最小 survivor 前后 | 读放大和并发收益 |
| end-to-end | 5GB/25GB raw | create→pack→import→mark-built→EC | 默认 | 阶段拆分和总时间 |

先做 5GB/25GB 大文件；小文件和 100GB 只在有明确需求或前序结果显示瓶颈时追加。200GB 仍按原计划最后做。

### 3.3 冷缓存与测量

- 每个 measured 操作前 `sync` + drop page cache；与现有 `run-case.sh` 一致。
- 单独记录 wall、CPU、用户/系统 CPU、峰值 RSS、`rchar/wchar`、`read_bytes/write_bytes`、读/写带宽。
- `dataset create`、`import-shard`、`mark-built` 等元数据阶段单独计时，不能混入 pack/EC。
- 单次测量只改一个因素；没有 ≥10% 收益就停止扩展。
- 保留 `results.csv`、samples 和命令日志；不手工改结果。

## 4. 优化顺序

### P2.1 validate 去重读（25GB 跑完后第一项）

实现状态：已完成 `VerifyStripeStreamingHashed`；`stage=all` 在 RS 校验的同一次读取中计算 DATA SHA，`stage=data` 保持独立 SHA 行为。

5GB 实测（2026-12-05）：

| 版本 | 并发 | wall(s) | CPU% | 峰值 RSS(MiB) | 逻辑读(GB) | 磁盘读(MB/s) |
|---|---|---:|---:|---:|---:|---:|
| 旧 validate | 1 核 | 608.6 | 91.0 | 290.0 | 99.0 | 99.5 |
| 旧 validate | 默认 | 475.4 | 101.3 | 312.7 | 99.0 | 125.1 |
| 去重读 | 1 核 | 513.3 | 86.7 | 289.9 | 59.5 | 115.9 |
| 去重读 | 默认 | 626.4 / 627.9 | 100.6 | 318.0 | 59.5 | 94.9 |

结论：

- 逻辑读从约 99GB 降到 59.5GB，减少约 40%，目标达到。
- 1 核 wall 从 608.6s 降到 513.3s，约 -15.6%。
- 默认并发 wall 反而从 475.4s 升到 626–628s；两次结果稳定，不是单次噪声。
- 默认磁盘读带宽从约 125MB/s 降到约 95MB/s。原因假设：旧实现先按 DATA 文件顺序读一遍，`validateEC` 再读 12 个 shard 时 DATA 已在 page cache；新实现只保留 12 shard 交错的 8MiB 读取，HDD RAID 上顺序性变差。
- 因此 validate 去重读**逻辑上正确，但默认并发 HDD 性能未通过**。下一步应先测更大的 chunk（16/32/64MiB）或保留 DATA 顺序读、避免 EC 交错读取破坏 HDD 顺序性，再决定是否接受该优化。

下一步：

1. 给 validate 增加可配置 chunk size，先测 8/16/32/64MiB。
2. 对比“去重读 + 大 chunk”和“旧两阶段 + page cache”两种路径。
3. 只有 wall 不低于旧默认并发，才保留去重读。
4. 去重读的 1 核收益保留；默认并发按实测决定。

### P2.2 pack/copy/unpack 基准

1. 先测单文件单流，不先改代码。
2. 确认单文件 SHA 是否限制吞吐。
3. 再测多 shard 串行和 2–3 并行；HDD RAID 不按核数放大。
4. `unpack` 单独看 I/O；不要套用 pack/copy 的 SHA 结论。
5. 只有在基准显示明确收益时，才引入并行 pack/copy。

### P2.3 recover 最小 survivor

1. 丢失 1 个 DATA 时，只选 k 个 survivor；例如 7 个 DATA + 1 个 EC。
2. 保持 expected SHA 校验和 `Commit` 前比较。
3. 先测读放大，再测 2–3 个并行读。
4. 覆盖丢失 DATA 和丢失 EC 两种情况。

### P2.4 单输出 SHA

- pack/copy/preload 的单文件只能做 I/O 与 hash 重叠，或换更快 SHA；不能拆段并行。
- 先测纯 hash 上限，再决定是否值得引入新 SHA 实现。
- 不为单文件操作套 P1a 的多输出 worker 模型。

### P2.5 原始数据到 EC 的端到端

- 组件基准完成后再做。
- 端到端只用于验证阶段拆分和总吞吐，不用来替代单元基准。
- 先 5GB，再 25GB；100GB 按需。

## 5. 验收标准

- validate `stage=all` 的 DATA 只读一次；5GB 逻辑读从约 99GB 降到约 59.5GB，25GB 从约 496GB 降到约 297GB。
- recover 丢失 1 个 DATA 时，读取量接近 k 个 survivor，而不是全部 k+m。
- pack/copy 有单文件基线和多 shard 基线；结果包含 stream/legacy、1 核/默认。
- unpack 有无 SHA 的独立基线，不把 pack 的 SHA 结论外推。
- 任何并行改动必须记录 CPU、RSS、读/写带宽；没有 ≥10% 收益不保留。
- 所有功能测试和恢复 SHA 校验保持通过。

## 6. 待确认问题

1. 生产环境的原始数据是小文件为主还是大文件为主？这决定 `pack-small` 是否值得优先。
2. `shard copy` 的主要用途是副本迁移、冷备还是恢复 staging？不同用途对并发和校验要求不同。
3. HDD RAID 实际可承受几个并发顺序读/写流？需要 1/2/3/4 流对比。
4. 单文件 SHA 的纯吞吐上限是多少？需要独立 microbenchmark。
5. 100GB 档是否必须重跑 pack/copy，还是 25GB 结论足够？
6. 端到端实验是否需要纳入 WebUI/作业调度开销？当前只测 CLI 数据面。

## 7. 外部研究参考

> 这些文献不是 packfs 的直接基准，只作为实验设计和参数假设的依据。
> 目前没有找到严格针对“HDD RAID + 百 GB shard + SHA-256 + EC”组合的论文；该组合仍需自行实测。

### 7.1 文献与主要结论

| 文献 | 主要结论 | 对 packfs 的含义 |
|---|---|---|
| [Linux Block IO: Introducing Multi-queue SSD Access on Multi-core Systems](https://dl.acm.org/doi/10.1145/2485732.2485740)（Bjørling et al., SYSTOR 2013） | 用 per-CPU software queue 映射 hardware queue，降低传统块层锁竞争；blk-mq 的基础 | 多队列主要服务高 IOPS/多核；HDD RAID 先不因它引入高并发 |
| [Improving Block-level Efficiency with scsi-mq](https://arxiv.org/abs/1504.07481)（Caldwell, 2015） | scsi-mq 可降低 SCSI 写延迟、提高 CPU 空闲时间；旧单队列块层有 IOPS 上限 | 块层并发对高速设备更有意义；HDD 瓶颈更可能是寻道和控制器 |
| [Understanding Modern Storage APIs](https://dl.acm.org/doi/abs/10.1145/3534056.3534945)（Didona et al., SYSTOR 2022） | libaio/SPDK/io_uring 对比；io_uring polling 可接近 SPDK，但需要约 2x CPU；CPU 紧张时性能明显下降 | NVMe 阶段再评估 io_uring；HDD 不优先 polling |
| [Performance Characterization of Modern Storage Stacks](https://research.vu.nl/en/publications/performance-characterization-of-modern-storage-stacks-posix-io-li/)（Doekemeijer et al., CHEOPS 2023） | 高负载下 io_uring 可明显慢于 SPDK；轮询提升吞吐但增加 CPU；Linux I/O scheduler 有可观测开销 | 不把 NVMe 用户态 I/O 结论直接套到 HDD；先测 CPU/带宽 |
| [Explorations and Exploitation for Parity-based RAIDs with Ultra-fast SSDs](https://dl.acm.org/doi/10.1145/3627992)（StRAID, ACM TOS 2024） | Linux MD 集中式 worker 在高速 SSD 上有锁竞争；stripe-threaded RAID 可大幅提升写吞吐 | 软件 RAID 的并发架构会影响扩展性；HDD 先测 1/2/3 流，不直接照搬 SSD 结论 |
| [Algorithm Engineering for Large Data Sets](https://ae.iti.kit.edu/documents/theses/DementievDiss.pdf)（Dementiev, 2006，第 2 章） | 多磁盘并行、I/O 与计算重叠、流水线可显著减少等待；并行磁盘带宽不一定线性扩展 | pack/copy 应优先做 I/O 与 SHA 的有界流水线；多 shard 并发要实测 |
| [New Directions in Storage, Hard-disks With Built-in Networking](https://pos.sissa.it/239/029/pdf)（Fuhrmann et al., PoS 2015） | 12 盘 RAID-6 的总带宽随并发读流增加进入平台期；低/中并发 RAID 更优，极高并发适合大量独立单元 | validate/recover 的并行流从 2–3 开始测，不按核数放大 |
| [Anticipatory Scheduling](https://dl.acm.org/doi/10.1145/502034.502046)（Iyer & Druschel, SOSP 2001） | 同步 I/O 的“deceptive idleness”会导致额外寻道；预测下一个请求可提升 HDD 吞吐 | HDD 上保持大 chunk、顺序读和有限并发，避免过多随机流 |

### 7.2 对实验设计的直接约束

1. **HDD RAID 基线**：先测 1/2/3/4 个顺序流，确定带宽平台；不把 io_uring、polling、SPDK 作为第一轮变量。
2. **NVMe 作为独立实验线**：再引入 io_uring/SPDK、深队列、O_DIRECT；同时记录 CPU 成本。
3. **pack/copy 单文件**：SHA-256 是串行链，不能靠多线程拆一个文件；优先测 I/O 与 hash 重叠、单文件吞吐上限。
4. **pack/copy 多 shard**：可以并行独立 shard，但必须限制并发流；用 2–3 个 worker 做对比，不以 CPU 核数为默认。
5. **validate/recover**：先去掉重复读和多余 survivor，再测 2–3 个并行读；不要用“多开 goroutine”替代 I/O 结构优化。
6. **端到端**：组件基准完成后再做；阶段分开计时，避免把 pack 的 SHA、元数据扫描和 EC 编解码混成一个数字。

### 7.3 研究空白

- 没有直接覆盖“HDD RAID + 百 GB 顺序 shard + 写时 SHA-256 + EC”的论文；StRAID 和 Fuhrmann 只能提供架构和并发流数量的参考。
- HDD RAID 的实际并发流平台点、单文件 SHA 上限、pack/copy 的多 shard 扩展性都需要 packfs 自己测。
- 当前结论不能从 NVMe 论文外推；介质不同，瓶颈排序不同。
