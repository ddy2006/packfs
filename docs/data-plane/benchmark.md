# 数据面加载与搬运基准

> 状态：初稿；HDD RAID/NVMe 包络已测；pack/unpack/copy 基准待执行；外部研究参考已补。
> 范围：从原始数据到 DATA shard 的准备、shard 搬运/解包，以及 validate/recover 的后续优化实验。
> 关联：[local-io.md](local-io.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/commands-db.md](../design/commands-db.md)。
> 原则：元数据面只记录，数据面计算；分块流式；BLAKE3 单文件在库内自动并行，外层不重复拆 hasher；先测瓶颈再优化。
>
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256；文中标注 SHA-256 的实测数字保留为历史基线。
>
> **2026-12 命令名迁移**：目标设计使用 `arcset import-data-shard`（原 `import-data`）、`arcset import-parity`（原 `import-ec`）和 `arcset import-recovered`（原 `import-shard --metadata-dir`）。本文历史命令输出保留旧名，便于复现旧数据。
>
> **2026-12-06 validate 设计变更**：`stripe validate` 收敛为 stripe 级 DATA checksum 校验；`--group` 缺省 0，`--stripe-seq` 必填；不读 EC，不做 RS，没有 `--stage` / `--deep`。EC 校验属于恢复流水线：按需取回 EC，用 `shard verify --checksum` 校验，集齐 k 个 survivor 后恢复。本文中旧的 stage/RS/两阶段/去重读数字保留作历史；目标设计见 [../design/validate.md](../design/validate.md)。
>
> **2026-12-07 命令迁移**：目标命令为 `stripe ec` / `stripe validate` / `stripe recover`；本文历史基准中的 `arcset validate` / `arcset recover` / `shard ec` / `shard pad` / `shard recover` 保留原名，仅作历史记录。

## 1. “快速加载数据”的范围

本文把“快速加载数据”限定为以下数据面路径，不把 EC 编解码本身算入加载：

```text
原始数据
  -> dataset create        元数据计划；stream 不计算源文件 checksum
  -> shard pack            原始文件 -> DATA shard；写时 checksum
  或 shard preload         已有 shard -> 计划路径；只做流式 checksum
  -> dataset import-shard  只写元数据
  -> dataset mark-built    只检查状态/数量/存在性/大小

shard 已存在后：
  -> shard copy            复制/移动 shard；写时 checksum
  -> shard unpack          shard -> 原始文件；不计算 checksum
  -> shard verify/validate 读取 shard 做 checksum 校验
  -> stripe recover        读取 survivor，重建缺失 DATA shard
```

EC 生成/校验/恢复的基线单独见 [ec-benchmark.md](ec-benchmark.md)，避免把 pack、copy、validate 和 EC 混成一个总耗时。

## 2. 已有工作与主要结论

### 2.1 已经实现的加载路径

| 路径 | 当前实现 | 状态 | 结论 |
|---|---|---|---|
| `dataset create` | stream 只做路径、大小、分组；legacy 保留源文件 checksum | P0 完成 | 元数据面不再读百 GB 数据；legacy 仅用于基线 |
| `dataset mark-built` | stream 只检查状态、数量、存在性、大小；legacy 全量重读 checksum | P0 完成 | 不再把构建完成变成第二次全量读 |
| `shard preload` | 硬链接已有 shard 到计划路径；单流式 checksum；输出 metadata TSV | P0 完成 | 25/50/100GB EC 测试用它隔离 pack；不是通用原始数据入口 |
| `shard pack` (bin) | stream 分块读、写 shard、写时 checksum；legacy 整 segment 读入内存 | P0 完成 | 代码和等价性测试已有；**没有独立性能数据** |
| `shard copy` | stream `CopyRange` + `AtomicWriter`；legacy 整体拷贝 | P0.5 完成 | 只有功能测试；**没有性能数据** |
| `shard unpack` (bin) | stream 按 segment 写原始文件；不计算 checksum；legacy 整 shard 读入内存 | P0.5 完成 | 只有功能测试；**没有性能数据** |
| `shard verify` / `stripe validate` | stripe validate 对单 stripe 读 DATA 做 checksum | 已实现 | 不读 EC、不做 RS；EC 在恢复时用 `shard verify` 校验 |
| `stripe recover` | 读取 survivor，重建该 stripe 的全部坏 DATA；写时 checksum | 已实现 | 只重建 DATA；EC 用 `stripe ec` |

### 2.2 已有实测结论

EC P1a（5GB，8+4，机械盘 RAID）：

- 默认 gen 从旧 stream 的 541.7s 降到 **299.2s**，降低 44.8%。
- 相对 legacy 257.5s 只慢 16.2%；P1b 暂不触发。
- 默认 CPU 161.3%，峰值 RSS 130.7MiB；说明多 EC 输出 hash 已并行。
- 1 核 gen 526.6s，旧 SHA-256 串行仍是上限（历史）。
- 25GB P1a：默认 gen 1485.3s，旧 stream 2724.5s，legacy 1327.4s；5GB 按 5 倍折算 1496s，线性扩展良好。
- 恢复 checksum 与 manifest 一致。

validate/recover（旧 RS validate 历史）：

- 旧 validate 应用层没有并发；`validateData` 逐个 DATA 做 checksum，`validateEC` 逐个 stripe 做 RS 校验。
- 旧实现默认相对 1 核约 1.25–1.35x；`reedsolomon.Verify` 内部可能并行，但应用层仍是单流。
- 旧 validate 的主要问题是 DATA 被读两遍：
  - 5GB 逻辑读约 99GB，最小约 59.5GB。
  - 25GB 逻辑读约 496GB，最小约 297GB。
- 2026-12-06 起 `stripe validate` 收敛为 stripe 级 DATA checksum；EC 校验移到恢复流水线。上述数字只作历史。
- recover 默认相对 1 核只有约 1.02–1.03x，基本是 I/O bound。
- recover 当前读取全部可用 survivor：
  - 5GB 读约 54.4GB，最小约 39.7GB。
  - 25GB 读约 298GB，最小约 198GB。

### 2.3 硬件 I/O 包络（2026-12-06）

目的：给 preload、EC gen、validate、recover 一个同拓扑、同读写比例的分母，不再用单路峰值或 EC 实测值代替包络。

方法：

- 临时脚本 `tmp/io-envelope.sh`（未入库），每路一个 `dd`，默认 8MiB 块，`O_DIRECT`。
- 读写使用独立文件 `read.dat` / `write.dat`，避免同 inode 读写锁干扰。
- 每组固定总字节：dcu 24GiB/组；p419 120GiB/组。8:1 用 dcu 18GiB、p419 180GiB。
- 记录 wall、聚合 MB/s、CPU busy、iowait、`/proc/diskstats` 读/写带宽。
- 结果保存在 `tmp/results/dcu`、`tmp/results/p419`。

测试环境：

| 主机 | 存储 | 拓扑 | CPU/内存 | 文件系统 |
|---|---|---|---|---|
| dcu | `/dev/sda3` 10.9T | PERC H710P 硬件 RAID 单卷 | 24 核 Xeon E5-2620 v2 / 219GB | XFS，`sunit=0 swidth=0` |
| p419 | `/opt` 4.8T | `md0` RAID0，2× Intel NVMe | 96 核 EPYC 7443 / 251GB | XFS，`sunit=1024 swidth=2048` |

dcu HDD RAID（MB/s）：

| 流数 | 读 | 写 | 混合 1:1 |
|---:|---:|---:|---:|
| 1 | 512.8 | 523.1 | — |
| 2 | 371.6 | 484.8 | 422.9 |
| 4 | 326.1 | 474.8 | **113.5** |
| 6 | — | — | 248.8 |
| 8 | 314.4 | 422.5 | 298.6 |
| 12 | 356.3 | 401.0 | 296.1 |

dcu 按操作比例（8MiB）：

| 场景 | 流数 | 聚合 | 读 | 写 | CPU | iowait |
|---|---|---:|---:|---:|---:|---:|
| EC gen 2:1 | 12（8R+4W） | 278.9 | 186.0 | 93.0 | 0.9% | 30.3% |
| recover 8:1 | 9（8R+1W） | 308.0 | 273.8 | 34.2 | 0.7% | 24.3% |

p419 NVMe RAID0（GB/s）：

| 流数 | 读 | 写 | 混合 1:1 |
|---:|---:|---:|---:|
| 1 | 7.80 | 7.06 | — |
| 2 | 10.97 | 7.18 | 9.00 |
| 4 | 12.87 | 7.26 | 9.35 |
| 8 | 13.70 | 7.23 | 9.45 |
| 12 | 13.72 | 7.24 | 9.45 |

p419 按操作比例（8MiB）：

| 场景 | 流数 | 聚合 | 读 | 写 | CPU | iowait |
|---|---|---:|---:|---:|---:|---:|
| EC gen 2:1 | 12（8R+4W） | 10.59 | 7.06 | 3.53 | 2.0% | 8.1% |
| recover 8:1 | 9（8R+1W） | 12.58 | 11.18 | 1.40 | 1.1% | 7.7% |

**dcu 8MiB 病态点**：2 读 + 2 写、1:1、24GiB 时聚合仅 113.5MB/s；同一场景改为：

| 块大小 | wall | 聚合 MB/s |
|---:|---:|---:|
| 8MiB | 227.1s | 113.5 |
| 16MiB | 75.2s | 342.8 |
| 32MiB | 72.8s | 353.8 |
| 64MiB | 64.6s | 398.9 |

该点用独立读写文件、4GiB 小数据量均可复现，排除同 inode 锁和缓存因素，属于请求大小/队列深度相关。结论：

1. dcu 上不要用 2 路并行 copy（2 读 + 2 写）配 8MiB；优先 1 路、3 路，或把块提高到 ≥16MiB。
2. EC gen 2:1、12 流和 recover 8:1、9 流在 8MiB 下正常，不受该病态点影响。
3. p419 NVMe RAID0 没有该问题，混合 1:1 从 2 流起稳定在约 9.4GB/s。

**与当前操作对照**：

- EC gen 25GB：1485.3s，约 201MB/s；对 dcu 2:1 包络 278.9MB/s，约 72%，带宽仍有约 39% 提升空间。
- recover 25GB（冷缓存）：旧实现 1523s，读 273GB，约 179MB/s；最小 survivor 串行 1273.7s，读 198.4GB，约 155.8MB/s；并行 reader 8MiB 1039.6s，读 198.4GB，读带宽 190.8MB/s，读写合计 214.9MB/s。相对旧实现 wall -31.7%，相对串行 -18.4%。
- recover chunk 16/32/64MiB：1022.3/1014.4/1013.2s；64MiB 相对 8MiB 仅快 2.5%，读写合计 220.4MB/s，约为 8:1 包络 308MB/s 的 71.6%。此前写的 62% 是拿只读带宽除以聚合包络，分母不一致；按读写合计应为 70%–72%。
- 每 survivor 双缓冲（队列深度 2）64MiB：993.8s，读写合计 224.7MB/s，约 73.0%；相对 64MiB 单缓冲只快 1.9%，没有保留。
- p419 NVMe recover 25GB（冷缓存）：64MiB 33.0s，读 197.6GB、写 24.5GB，合计约 6.73GB/s，为 8:1 包络 12.58GB/s 的 53.5%；8MiB 约 38.9s，64MiB 相对 8MiB 快约 14%。队列深度 2 无稳定收益。CPU 约 5%–6%，iowait 1.4%，NVMe 上瓶颈已转向 RS/流水线，不是原始 I/O。
- `enc.ReconstructSome` 只比全量重建快 1.5%；并行 reader 又降 18.4%，iowait 从 1.9% 升到 18.5%，说明 HDD 恢复仍有 I/O 等待。HDD 上 64MiB 的 2.5% 收益不足以改默认，NVMe 可以显式用 64MiB。
- `stripe validate` 只做单 stripe 的 DATA checksum，不读 EC，不做 RS；旧 RS 两阶段 validate 的 137MB/s 只作历史。EC 校验在恢复时按需进行。

边界：

- dcu 为硬件 RAID，RAID 级别和 cache policy 未读取（无 storcli）；结果只代表该卷。
- p419 是 2 块 NVMe 的 RAID0，不是单盘；`dd` 每进程同步 I/O，深队列/io_uring 未测。
- 包络用每方向一个文件；真实操作是多 shard/多文件，placement 和 XFS 分配组影响未覆盖。
- 原始 I/O 的 CPU 不是瓶颈；EC gen/recover 的 checksum/RS 计算成本仍要单独测。

### 2.4 尚未回答的问题

- `pack`/`copy` 单文件 checksum 是否是主要瓶颈？还没有独立基准。
- `pack` 从大量小文件构建时，元数据和文件打开开销占多少？
- HDD RAID 的 2 路 copy 在 8MiB 下会掉到约 114MB/s；真实 preload/copy 是否复现？是否统一改用 ≥16MiB 或避免 2 路并行？
- `unpack` 没有 checksum，是否已经接近磁盘上限？是否值得并行文件/segment？
- stripe 级 DATA validate 在 HDD/JBOD/NVMe 上的并发默认值和失败 shard 汇总方式；旧的 RS 两阶段/去重读问题作废。
- recover 最小 survivor 已在 dcu/p419 实测；HDD 64MiB 约 1013s，NVMe 64MiB 约 33s。队列深度 2 无稳定收益，已回退。
- 从原始数据到 EC 的端到端时间如何拆分？不能只报总时间。
- NVMe 深队列/io_uring 是否能超过当前 `dd` 包络？

## 3. 实验设计

### 3.1 两条独立实验线

**EC 线**：保持现有方式，用 preload 隔离 EC：

```text
已有 shard -> preload -> EC 生成/校验/恢复
```

**Build/data-plane 线**：从原始数据开始：

```text
raw source -> dataset create -> shard pack -> import-shard
           -> mark-built -> arcset append/import-data-shard -> EC
```

两条线分开计时；端到端只在组件基准完成后做一次，不替代组件基准。

### 3.2 最小实验矩阵

| 实验 | 输入 | 操作 | 对比 | 目的 |
|---|---|---|---|---|
| pack-large | 8 × 5GB/25GB 原始大文件 | pack | stream/legacy，1 核/默认 | 吞吐、RSS、checksum 成本 |
| pack-small | 5GB、1 万级小文件 | dataset create + pack | stream | 文件数/元数据开销 |
| copy-single | 1 个 25GB shard | copy | stream/legacy | 单文件 copy 上限 |
| copy-multi | 8 个 25GB shard | copy | 串行；后续 2–3 并行 | 多 shard 并发收益 |
| unpack | 25GB bin shard | unpack | stream/legacy | 无 checksum 的 I/O 路径 |
| preload | 25GB shard | preload | 单流 hash | 单文件 checksum 基准 |
| validate-stripe | 5GB/25GB arcset | `stripe validate --arcset-id=ID --group=0 --stripe-seq=N` | 1 核/默认 | 单 stripe DATA checksum 成本 |
| verify-ec | 恢复时取回的 EC shard | `shard verify --arcset-id --checksum` | 1 核/默认 | EC checksum 成本 |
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

### P2.1 validate 去重读（历史，已被 checksum-only 设计取代）

> 2026-12-06 起 `stripe validate` 收敛为 stripe 级 DATA checksum；EC 校验移到恢复流水线。本节记录旧 RS 实现的两阶段/去重读实验，不再作为目标。新设计见 [../design/validate.md](../design/validate.md)。

实现状态：旧实现 `stage=all` 在 RS 校验的同一次读取中计算 DATA checksum，`stage=data` 保持独立 checksum 行为。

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

以下旧步骤已作废：`stripe validate` 不再走 RS 两阶段/去重读，改为 stripe 级 DATA checksum；新的 validate 基准只测单 stripe DATA checksum，EC checksum 在恢复流水线里单独测。

### P2.2 pack/copy/unpack 基准

1. 先测单文件单流，不先改代码。
2. 确认单文件 checksum 是否限制吞吐。
3. 再测多 shard 串行和 2–3 并行；HDD RAID 不按核数放大。
4. `unpack` 单独看 I/O；不要套用 pack/copy 的 checksum 结论。
5. 只有在基准显示明确收益时，才引入并行 pack/copy。

### P2.3 recover 最小 survivor

1. 丢失 1 个 DATA 时，只选 k 个 survivor；例如 7 个 DATA + 1 个 EC。
2. 保持 expected checksum 校验和 `Commit` 前比较。
3. 先测读放大，再测 2–3 个并行读。
4. 覆盖丢失 DATA 和丢失 EC 两种情况。

### P2.4 单输出 checksum

- pack/copy/preload 的单文件使用 BLAKE3，库内自动并行；不需要外层拆段。
- 先测纯 hash 上限和 8 MiB 读块的效果，再决定是否调整并发；不引入 per-hasher worker 参数。
- 不为单文件操作套 P1a 的多输出 worker 模型；EC 多 writer 使用 serial-hash 模式。

### P2.5 原始数据到 EC 的端到端

- 组件基准完成后再做。
- 端到端只用于验证阶段拆分和总吞吐，不用来替代单元基准。
- 先 5GB，再 25GB；100GB 按需。

## 5. 验收标准

- `stripe validate` 每个 stripe 只读 k 个 DATA；不读 EC，不做 RS。EC checksum 在恢复流水线里用 `shard verify` 校验。旧 RS 两阶段/去重读的读放大只作历史。
- recover 丢失 1 个 DATA 时，读取量接近 k 个 survivor，而不是全部 k+m。
- pack/copy 有单文件基线和多 shard 基线；结果包含 stream/legacy、1 核/默认。
- unpack 有无 checksum 的独立基线，不把 pack 的 checksum 结论外推。
- 任何并行改动必须记录 CPU、RSS、读/写带宽；没有 ≥10% 收益不保留。
- 所有功能测试和恢复 checksum 校验保持通过。

## 6. 待确认问题

1. 生产环境的原始数据是小文件为主还是大文件为主？这决定 `pack-small` 是否值得优先。
2. `shard copy` 的主要用途是副本迁移、冷备还是恢复 staging？不同用途对并发和校验要求不同。
3. HDD RAID 的 2 路 copy 在 8MiB 下会掉到约 114MB/s；真实 preload/copy 是否复现？是否统一改用 ≥16MiB 或避免 2 路并行？
4. 单文件 checksum 的纯吞吐上限是多少？需要独立 microbenchmark。
5. 100GB 档是否必须重跑 pack/copy，还是 25GB 结论足够？
6. 端到端实验是否需要纳入 WebUI/作业调度开销？当前只测 CLI 数据面。

## 7. 外部研究参考

> 这些文献不是 packfs 的直接基准，只作为实验设计和参数假设的依据。
> 目前没有找到严格针对“HDD RAID + 百 GB shard + 旧 SHA-256 + EC”组合的论文（历史算法）；BLAKE3 组合仍需自行实测。

### 7.1 文献与主要结论

| 文献 | 主要结论 | 对 packfs 的含义 |
|---|---|---|
| [Linux Block IO: Introducing Multi-queue SSD Access on Multi-core Systems](https://dl.acm.org/doi/10.1145/2485732.2485740)（Bjørling et al., SYSTOR 2013） | 用 per-CPU software queue 映射 hardware queue，降低传统块层锁竞争；blk-mq 的基础 | 多队列主要服务高 IOPS/多核；HDD RAID 先不因它引入高并发 |
| [Improving Block-level Efficiency with scsi-mq](https://arxiv.org/abs/1504.07481)（Caldwell, 2015） | scsi-mq 可降低 SCSI 写延迟、提高 CPU 空闲时间；旧单队列块层有 IOPS 上限 | 块层并发对高速设备更有意义；HDD 瓶颈更可能是寻道和控制器 |
| [Understanding Modern Storage APIs](https://dl.acm.org/doi/abs/10.1145/3534056.3534945)（Didona et al., SYSTOR 2022） | libaio/SPDK/io_uring 对比；io_uring polling 可接近 SPDK，但需要约 2x CPU；CPU 紧张时性能明显下降 | NVMe 阶段再评估 io_uring；HDD 不优先 polling |
| [Performance Characterization of Modern Storage Stacks](https://research.vu.nl/en/publications/performance-characterization-of-modern-storage-stacks-posix-io-li/)（Doekemeijer et al., CHEOPS 2023） | 高负载下 io_uring 可明显慢于 SPDK；轮询提升吞吐但增加 CPU；Linux I/O scheduler 有可观测开销 | 不把 NVMe 用户态 I/O 结论直接套到 HDD；先测 CPU/带宽 |
| [Explorations and Exploitation for Parity-based RAIDs with Ultra-fast SSDs](https://dl.acm.org/doi/10.1145/3627992)（StRAID, ACM TOS 2024） | Linux MD 集中式 worker 在高速 SSD 上有锁竞争；stripe-threaded RAID 可大幅提升写吞吐 | 软件 RAID 的并发架构会影响扩展性；HDD 先测 1/2/3 流，不直接照搬 SSD 结论 |
| [Algorithm Engineering for Large Data Sets](https://ae.iti.kit.edu/documents/theses/DementievDiss.pdf)（Dementiev, 2006，第 2 章） | 多磁盘并行、I/O 与计算重叠、流水线可显著减少等待；并行磁盘带宽不一定线性扩展 | pack/copy 应优先做 I/O 与 checksum 的有界流水线；多 shard 并发要实测 |
| [New Directions in Storage, Hard-disks With Built-in Networking](https://pos.sissa.it/239/029/pdf)（Fuhrmann et al., PoS 2015） | 12 盘 RAID-6 的总带宽随并发读流增加进入平台期；低/中并发 RAID 更优，极高并发适合大量独立单元 | validate/recover 的并行流从 2–3 开始测，不按核数放大 |
| [Anticipatory Scheduling](https://dl.acm.org/doi/10.1145/502034.502046)（Iyer & Druschel, SOSP 2001） | 同步 I/O 的“deceptive idleness”会导致额外寻道；预测下一个请求可提升 HDD 吞吐 | HDD 上保持大 chunk、顺序读和有限并发，避免过多随机流 |

### 7.2 对实验设计的直接约束

1. **HDD RAID 基线**：先测 1/2/3/4 个顺序流，确定带宽平台；不把 io_uring、polling、SPDK 作为第一轮变量。
2. **NVMe 作为独立实验线**：再引入 io_uring/SPDK、深队列、O_DIRECT；同时记录 CPU 成本。
3. **pack/copy 单文件**：旧 SHA-256 是串行链（历史）；BLAKE3 单文件在库内自动并行，优先测 8 MiB 读块、I/O 与 hash 重叠、单文件吞吐上限。
4. **pack/copy 多 shard**：可以并行独立 shard，但必须限制并发流；用 2–3 个 worker 做对比，不以 CPU 核数为默认。
5. **validate/recover**：先去掉重复读和多余 survivor，再测 2–3 个并行读；不要用“多开 goroutine”替代 I/O 结构优化。
6. **端到端**：组件基准完成后再做；阶段分开计时，避免把 pack 的 checksum、元数据扫描和 EC 编解码混成一个数字。

### 7.3 研究空白

- 没有直接覆盖“HDD RAID + 百 GB 顺序 shard + 写时 BLAKE3 + EC”的论文；StRAID 和 Fuhrmann 只能提供架构和并发流数量的参考。
- HDD RAID 的实际并发流平台点、单文件 checksum 上限、pack/copy 的多 shard 扩展性都需要 packfs 自己测。
- 当前结论不能从 NVMe 论文外推；介质不同，瓶颈排序不同。
