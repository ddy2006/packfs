# Shard EC 测试与优化

> 状态：初稿；5GB/25GB 基线已填，硬件包络见 [benchmark.md](benchmark.md#23-硬件-io-包络2026-12-06)。
> 范围：第一轮 8+4；每个源文件 25/50/100/200 GB；每档 8 个源文件。5 GB 档只用于代码改动后的功能/趋势预检，不纳入正式基线。后续只做最小追加：25 GB 档的 4+2、8+2，以及必要时 NVMe/并发扩展。400 GB、8+6、m>6 暂不执行。
> 目标：为 `stripe ec`、`stripe validate`、`stripe recover` 的流式实现建立可重复基线；确定生成、校验、恢复的 CPU 并发、峰值内存和 I/O；为代码优化、机械盘 RAID/NVMe、不同内存/核数、单节点多实例和 k+m 选型提供依据；最终提高 EC 相关操作吞吐。
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256；文中标注 SHA-256 的实测数字保留为历史基线。
> 数据面分块 I/O、checksum 生命周期、设备自适应和 `shardio` 设计见 [local-io.md](local-io.md)；validate/recover/pack/unpack/copy 的后续实验见 [benchmark.md](benchmark.md)。
>
> **2026-12 命令名迁移**：目标设计使用 `arcset import-data-shard`（原 `import-data`）、`arcset import-parity`（原 `import-ec`）和 `arcset import-recovered`（原 `import-shard --metadata-dir`）。本文历史命令输出保留旧名，便于复现旧数据。
>
> **2026-12-06 validate 设计变更**：`stripe validate` 收敛为 stripe 级 DATA checksum，不读 EC、不做 RS；EC 校验移到恢复流水线（`shard verify --checksum`）。本文中旧的 RS validate 数据保留作历史；目标设计见 [../design/validate.md](../design/validate.md)。
>
> **2026-12-07 命令迁移**：目标命令为 `stripe ec` / `stripe validate` / `stripe recover`；本文历史基准中的 `arcset validate` / `arcset recover` / `shard ec` / `shard pad` / `shard recover` 保留原名，仅作历史记录。

## 1. 目的与范围

### 1.1 目的

- 测量 shard EC 三个核心操作的吞吐、CPU、峰值内存和 I/O：
  - 生成：`stripe ec`，一次一个 stripe
  - 校验：目标为单 stripe DATA checksum（`stripe validate --group/--stripe-seq`）；EC 在恢复时用 `shard verify --checksum`
  - 恢复：`stripe recover`，丢失一个 DATA shard
- 判断每个操作适合单核还是多核，以及单个 EC 操作内部是否值得启用多线程。
- 判断瓶颈在 RS 编码、内存分配/GC、机械盘 RAID 缓存/寻道、还是 NVMe 带宽。
- 为后续优化 `internal/ec`、`internal/ecbuild`、`internal/validate`、`internal/recoverec` 提供依据。
- 为不同硬件配置选择参数：机械盘 RAID、NVMe、可用内存、CPU core 数。
- 为单节点多实例部署提供依据：每实例内存、CPU、磁盘队列、实例数量和聚合吞吐。
- 为 k+m 选型提供依据：空间利用率 `k/(k+m)`、可靠性 `m`、编码 CPU、峰值内存、恢复读放大和下游磁带开销。
- 最终目标：提高 EC 生成、校验、恢复的吞吐，同时控制峰值内存。

### 1.2 非目标

- 第一轮不做 4+2、8+2、8+6 的配置对比；只在 8+4 基线完成后，按 25 GB 档做最小追加。
- 不测 `m=0`；`m=0` 不是纠删码。当前 m 只允许 `2/4/6`，且 `k+m ≤ 24`；m=8 超出限制，不会出现在测试矩阵中。
- 不做 400 GB 档；第一轮只覆盖 25/50/100/200 GB，400 GB 等基线完成后再评估。
- 不做全量 chunk size、CPU core、实例数、磁盘类型的笛卡尔积。
- 第一轮不做 NVMe；只在机械盘 RAID 基线完成后，按需在 25 GB 档做介质对比。
- 不做多节点、网络、FUSE 和 WebUI 性能测试。
- 第一轮只做 P0 最小实现：流式 bin pack、EC/recover 写时 checksum、preload、元数据面去 checksum；不做设备自适应、io_uring、多实例调度等后续优化。

### 1.3 测试设计原则

采用“一套基线 + 条件触发的单变量追加”，不铺全矩阵。

- 第一轮固定：8+4、机械盘 RAID、单实例、默认 chunk 8 MiB、25/50/100/200 GB、生成/校验/恢复各测 1 核与默认并发。
- 第一轮每个操作只测一次；只有结果异常、与预期差异明显，或两次追加实验差异超过 10% 时，才补测一次确认。
- 追加实验每次只改变一个因素，优先在 25 GB 档、默认并发、相关操作上做。
- 追加实验没有 ≥10% 的吞吐或内存收益，就停止扩展。
- 未测配置只写分析假设，不写成实测结论。
- 明确不测：8+6、m>6、400 GB、全 k+m 矩阵、全 chunk 扫描、全 CPU core 扫描、全实例数矩阵。

最小追加实验预算：

| 实验 | 配置 | 档位 | 并发 | 操作 | 触发条件 | 预计测量次数 |
|---|---|---|---|---:|---|---:|---:|
| k+m | 4+2、8+2 | 25 GB | 默认 | 生成/校验/恢复 | 8+4 基线完成 | 6 |
| NVMe | 8+4 | 25 GB | 默认 | 生成/校验/恢复 | 有 NVMe 节点 | 3 |
| chunk | 8 MiB + 1 个替代值 | 25 GB | 默认 | 生成 | RSS 明显高于理论值或 syscall 占比高 | 1–2 |
| 单操作多线程 | 4/8 核 | 25 GB | 指定 | 生成 | 默认并发下 CPU 利用率低或扩展性差 | 2 |
| 多实例 | 2 实例 | 25 GB | 默认 | 生成/校验 | 产品部署需要 | 2 |

### 1.4 k+m 选型框架

当前实现约束：

```text
m ∈ {2, 4, 6}，m=0 表示不启用 EC
k + m ≤ 24
```

m=8 超出当前 m 限制，不作为候选。`m` 的绝对值不能单独判断是否浪费磁带，关键看校验盘占比：

```text
空间利用率 = k / (k + m)
校验开销   = m / (k + m)
```

| 配置 | 空间利用率 | 校验开销 | 容忍故障 | 流式内存量级 | 单位数据编码量级 | 恢复一个 DATA 的读取量 |
|---|---:|---:|---:|---:|---:|---:|
| 4+2 | 66.7% | 33.3% | 2 | 6 × chunk | 约 2 | 约 4S |
| 8+2 | 80.0% | 20.0% | 2 | 10 × chunk | 约 2 | 约 8S |
| 8+4 | 66.7% | 33.3% | 4 | 12 × chunk | 约 4 | 约 8S |
| 8+6 | 57.1% | 42.9% | 6 | 14 × chunk | 约 6 | 约 8S |
| 12+6 | 66.7% | 33.3% | 6 | 18 × chunk | 约 6 | 约 12S |

说明：

- “单位数据编码量级”按每个数据块参与 m 个校验块计算估算，量级约 `m`；整个 stripe 的计算总量约 `k × m`。实际受库实现、SIMD、并行度和 chunk 影响，必须实测。
- “恢复读取量”按相同 shard 大小估算；恢复一个 DATA shard 需要读取 k 个存活 shard。
- `8+6` 只作为高可靠/高磁带开销的分析对象，不进入第一轮；`12+6` 说明 m=6 也能做到 66.7% 利用率，但条带更大、内存和恢复成本更高，暂不测。
- 4+2 与 8+4 空间利用率相同，但可靠性不同；4+2 内存、编码和恢复读取量更低，8+4 容忍更多故障。
- 8+2 空间利用率最高，但 m 小、恢复仍需读 k=8 个 shard；适合磁带空间敏感、可靠性要求不高的场景。
- 8+6 容错最高，但 42.9% 的校验开销对下游磁带不友好；只有明确需要 6 重容错时才评估。

为理解 k+m 的影响，只做最小 L 形对比，不做全矩阵：

- `8+2` vs `8+4`：固定 k=8，观察 m 从 2 到 4 的编码 CPU、校验写入和可靠性变化。
- `4+2` vs `8+2`：固定 m=2，观察 k 从 4 到 8 的条带大小、内存、恢复读取和并发变化；注意两者 stripe 数不同。
- `4+2` vs `8+4`：空间利用率相同，比较可靠性、内存、编码和恢复吞吐。

## 2. 测试口径与术语

### 2.1 源文件与总输入

每个档位有 8 个源文件，每个文件大小为 S：

```text
总输入 = 8 × S
```

| 每个文件 S | 总输入 8S |
|---:|---:|
| 25 GB | 200 GB |
| 50 GB | 400 GB |
| 100 GB | 800 GB |
| 200 GB | 1.6 TB |

GB 按十进制 `1 GB = 1,000,000,000 bytes`。

### 2.2 shard 上限

第一版固定：

```text
shard_max_bytes = 100 GB
```

原因：

- `shard pack` 默认 `stream` 按 chunk 读写，内存约 8 MiB；`legacy` 仍会把整个 segment 读入内存，只用于基线对比。
- 200 GB 源文件会被拆成 2 个 100 GB shard，保持 EC 文件大小和恢复粒度可控。
- EC 文件大小上限保持 100 GB，符合当前 100 GB 级 shard 的设计目标。

### 2.3 shard、stripe 与 EC 输出

```text
k = 8，m = 4
```

| 每个文件 S | DATA shards | stripes | EC 文件大小 | EC 输出总量 | 峰值磁盘约 |
|---:|---:|---:|---:|---:|---:|
| 25 GB | 8 | 1 | 25 GB | 100 GB | 500 GB |
| 50 GB | 8 | 1 | 50 GB | 200 GB | 1 TB |
| 100 GB | 8 | 1 | 100 GB | 400 GB | 2 TB |
| 200 GB | 16 | 2 | 100 GB | 800 GB | 4 TB |

源文件实际大小为目标值的 98–100%，EC 文件大小取实际最大值；表中为上限。

峰值磁盘按以下估算，实际以 `du` 为准：

```text
源文件 8S + DATA shards 8S + EC 4S = 20S
```

200 GB 档峰值约 4 TB，dcu 的 11 TB 空间足够；但必须按档位清理，不能同时保留全部档位的源文件、shard 和 EC 输出。

### 2.4 测量对象

- 生成：按 stripe 循环 `stripe ec`，每次编码一个 stripe。
- 校验：目标为单 stripe DATA checksum（`stripe validate --group/--stripe-seq`）；不读 EC、不做 RS。EC checksum 在恢复流水线中用 `shard verify --checksum` 单独统计。`validate-plan` 和 `import-validation` 的元数据耗时单独记录，不混入。
- 恢复：删除一个 DATA shard，执行一次 `stripe recover`，再导入并校验。

## 3. 测试环境与限制

### 3.1 dcu 环境

- 24 vCPU；Intel Xeon E5-2620 v2，2.10 GHz。
- 219 GiB 内存。
- 10.9 TB 机械盘 RAID；`/dev/sda` 为硬件 RAID 逻辑盘，XFS。
  - 控制器：Broadcom / LSI MegaRAID SAS 2208，PERC H710P。
  - `rotational=1`，`write_cache=write back`，I/O 调度器 `mq-deadline`。
  - RAID 级别、条带宽度、BBU/缓存策略待确认；这些参数会显著影响并发写和恢复结果。
- 后续 NVMe 节点尚未实测；NVMe 的队列深度、延迟和带宽与机械盘 RAID 不同，不能直接套用本轮参数。
- Docker 可用；独立 PostgreSQL 容器可用。
- dcu 已有 `packfs/webui:local`（内含 `packfs` CLI）和 `packfs/database:local`；脚本默认使用这两个镜像，可用 `PACKFS_CLI_IMAGE` 覆盖。
- 有 `openssl`、`dd`、`cat`、`b3sum`；无 `fio`、`iostat`、`pidstat`。

### 3.2 已知限制

- 机械盘 RAID 的控制器写缓存、条带宽度和 RAID 级别会掩盖或放大并发差异；`/proc/diskstats` 只能看到逻辑设备，不能直接看到物理盘队列。
- 机械盘 RAID 上增加并发不一定提高吞吐；可能增加寻道、缓存抖动和恢复读放大。NVMe 上多并发更可能受益，但需要单独实测。
- 219 GiB page cache 和 RAID 写缓存会缓存部分数据；必须区分冷缓存和热缓存，并在结果中记录 RAID 缓存状态。
- `shard pack` 默认 `stream` 是分块读取；`legacy` 才是整 segment 读取，100 GB shard 约需 100 GB RSS，不能并行 pack。对比两种模式时必须记录 `--io-mode`。
- `stripe ec` 内部使用的 Reed-Solomon 库可能已经使用多核；`GOMAXPROCS=1` 才是单核基线；单操作内部多线程的收益需要实测。
- 第一轮只测 8+4；4+2/8+2 只在 25 GB 档做条件追加，不把 8+4 结论直接外推到其他 k/m。
- 200 GB 档有 2 个 stripe；结果包含多 stripe 的串行开销，不能与 25/50/100 GB 的单 stripe 结果直接等价。
- 单节点多实例尚未实测；实例数受每实例 `(k+m) × chunk` 内存、CPU、RAID 队列深度和 page cache 共同限制。
- 本阶段不测 400 GB；如后续需要，直接用 `stream` pack 或 `shard preload` 准备数据，再做 EC 基准。

## 4. 仿真数据生成

### 4.1 要求

- 每个档位 8 个文件，每个文件 S GB。
- 内容必须非零，且不能是所有文件重复同一份数据。
- 内容应接近不可压缩的高熵数据，避免压缩路径影响。
- 每个文件记录 BLAKE3 checksum，供恢复校验。
- 数据生成时间不计入 EC 操作时间。
- 生成完成后执行 `sync`，再 drop caches 后开始计时。

### 4.2 生成方式

脚本：`examples/ec-bench/gen-data.sh`。

生成规则：

- 8 个文件按 arcset DATA shard 命名：`<partition>/<seq>D-<dataset_key>-<原名>.<ext>`。
- 8+4、raid3、stripe 0 对应 `00/000D-dsbench01-0000.bin` 到 `07/000D-dsbench01-0007.bin`。
- 每个文件使用独立 AES-256-CTR key/IV，从 `/dev/zero` 生成高熵非零数据。
- 文件大小在目标值下方 0–2% 波动，保证不超过 shard 上限。
- 脚本输出 `manifest.tsv` 和 `generation.log`。
- `out_dir` 就是 arcset 的 `global` 根目录；其下直接创建 `00..07/` partition 目录，不再额外套一层 `global/`。

调用示例：

```sh
examples/ec-bench/gen-data.sh 25  /home/kaichao/packfs-ec-test/source/S25g
examples/ec-bench/gen-data.sh 100 /home/kaichao/packfs-ec-test/source/S100g
```

`manifest.tsv` 记录 `partition`、`stripe_seq`、`pos`、`dataset_key`、`type`、`path`、`bytes`、`checksum`；恢复测试以其中的 BLAKE3 checksum 为准。

### 4.3 目录布局

```text
/home/kaichao/packfs-ec-test/
├── arcsets/S100g/              # 原始 arcset 布局源数据
├── source/S100g/               # 硬链接 staging，排除 manifest/log
├── cases/S100g-8p4/
│   ├── dataset.db
│   ├── shard/
│   ├── arcset/
│   ├── meta/
│   ├── logs/
│   └── results.csv
├── run-all.status
├── run-all.log
└── run-all.nohup.log
```

### 4.4 生成时间

四档源数据总量：

```text
8 × (25 + 50 + 100 + 200) GB = 3 TB
```

dcu 写入包络约 400–520 MB/s，磁盘侧约 1.7–2.2 小时（3TB）；实际生成还受 `crypto/rand`/CPU 限制，当前按 150–200 MB/s 有效速率估计仍为 4–6 小时。第一轮先生成 25 GB 和 100 GB，再生成 50 GB 和 200 GB。

### 4.5 正确性用例

性能测试以高熵数据为主。每个文件使用独立 key/IV，内容不重复；恢复后必须与 manifest 中的 BLAKE3 checksum 一致。如需验证压缩路径，再单独生成可压缩数据；本阶段不测压缩。

## 5. 测试矩阵

### 5.1 操作与并发

每个档位测三个操作：

| 操作 | 命令 | 输入/输出 |
|------|------|-----------|
| 生成 | `stripe ec` | 读 8 个 DATA shard，写 4 个 EC 文件 |
| 校验 | `stripe validate --group=0 --stripe-seq=N` | 读 8 DATA；只做 checksum，不做 RS；不读 EC |
| 恢复 | `stripe recover` | 丢失 1 个 DATA，读 8 个 survivor（7 DATA + 1 EC），写 1 个 DATA |

每个操作测两种 Go 并发设置：

- `GOMAXPROCS=1`：单核基线。
- 默认值（dcu 上为 24）：观察库内并行和 GC 的实际用核。

第一版不测 `GOMAXPROCS=2/4/8`；只有 1 核和默认差异明显、且默认并发下 CPU 利用率偏低时，才对生成操作补 4/8 核。

### 5.2 条件追加实验（不在第一轮执行）

| 实验 | 配置 | 档位 | 并发 | 操作 | 触发条件 | 预计测量次数 |
|---|---|---|---|---:|---|---:|---:|
| k+m | 4+2、8+2 | 25 GB | 默认 | 生成/校验/恢复 | 8+4 基线完成 | 6 |
| NVMe | 8+4 | 25 GB | 默认 | 生成/校验/恢复 | 有 NVMe 节点 | 3 |
| chunk | 8 MiB + 1 个替代值 | 25 GB | 默认 | 生成 | RSS 明显高于 `(k+m) × chunk` 或 syscall 占比高 | 1–2 |
| 单操作多线程 | 4/8 核 | 25 GB | 指定 | 生成 | 默认并发下 CPU 利用率低或扩展性差 | 2 |
| 多实例 | 2 实例 | 25 GB | 默认 | 生成/校验 | 产品部署需要 | 2 |

追加实验的限制：

- 4+2、8+2 只测 25 GB 档，不测 50/100/200 GB。
- 不测 8+6、m>6；m=6 只做分析，不进入第一轮。
- 不测 4+2/8+2 的 1 核基线；配置对比统一用默认并发，避免重复 1 核测量。
- 每次只改变一个因素；没有 ≥10% 的吞吐或内存收益就停止。
- 所有追加实验在完成后清理生成文件，保留日志和 `results.csv`。

### 5.3 执行顺序

第一轮：

0. 5 GB 预检：stream/legacy 各跑一次，确认输出、恢复 checksum 和基本趋势；不作为正式基线。
1. 25 GB：生成、校验、恢复，各 1 核/默认。
2. 100 GB：生成、校验、恢复，各 1 核/默认。
3. 50 GB：生成、校验、恢复，各 1 核/默认。
4. 200 GB：生成、校验、恢复，各 1 核/默认。

每档结束后清理 `dataset`、`shard`、`arcset`、`meta`，保留日志、manifest 和结果 CSV；源文件在该档所有测试完成后删除。

第一轮完成后再按 5.2 决定是否做 k+m、NVMe、chunk、线程或多实例追加实验；不预先排入四档全矩阵。

### 5.4 每次测量的前置条件

```sh
sync
sudo sh -c 'echo 3 > /proc/sys/vm/drop_caches'
```

- 确认 dcu 没有其他重负载任务。
- 记录 `free -h`、`df -h`、`uptime`。
- 每个操作单独计时；不把 `dataset create`、`shard pack`、`import-shard` 的时间混入 EC 生成。
- 第一轮每个操作只测一次；只有结果异常，或追加实验与基线差异超过 10% 时，才补测一次确认，不默认做三次重复。

### 5.5 旧/新实现对比

P0 实现完成后，同一二进制提供两套路径：

```text
--io-mode=legacy   # 旧实现，用于复现基线
--io-mode=stream   # 新实现，默认
```

对比原则：

- 同一档位、同一源数据、同一冷缓存条件下，先跑 `legacy`，再跑 `stream`。
- `shard pack`、`stripe ec`、`stripe recover` 分别对比，不混在一个结果里。
- 25/50/100 GB 使用 `shard preload` 准备 DATA shard，避免 `shard pack` 的整 segment 内存影响 EC 对比；200 GB 必须用 `shard pack`。
- `legacy` 的 `stripe ec` 不计算 EC checksum，`stream` 写时计算；生成时间差异包含 checksum 成本，不能当作纯 I/O 差异。
- `legacy` 的 `dataset create` / `mark-built` 保留源文件 checksum 和全量重读；`stream` 不计算。这两步单独记录，不混入 EC 生成/校验/恢复计时。
- 只比较 wall time、CPU、峰值 RSS、逻辑/物理 I/O 和输出 checksum；至少确认输出字节或恢复 checksum 一致。
- 第一轮先跑 25 GB 对比；只有差异明显或结果异常，才扩展到 50/100/200 GB。

## 6. 测试步骤与命令

> 推荐直接使用 `examples/ec-bench/setup.sh`、`run-all.sh` 和 `run-case.sh`。`setup.sh` 负责镜像选择、独立 PostgreSQL 和 source 硬链接 staging；`run-case.sh <5|25|50|100|200>` 负责准备 dataset/arcset、跑生成/校验/恢复并写 `results.csv`；`run-all.sh` 串行跑第一轮四档。下面各节命令用于手工复核或排查。
>
> `run-case.sh` 支持 `--io-mode=stream|legacy` 和 `--preload|--no-preload`，也可用 `PACKFS_EC_IO_MODE` / `PACKFS_EC_PRELOAD`。默认 5/25/50/100 GB 用 preload，200 GB 用流式 pack。当前仍固定 8+4；4+2/8+2 的最小追加实验需要先参数化 k+m，不在第一轮后台任务中执行。

以下命令以 25 GB 档为例；其他档位替换 `S` 和目录名。`packfs` 命令在 CLI 容器内执行；`cold_start` 在 dcu 宿主机执行，二者通过相同的绝对路径访问数据。

### 6.1 变量与冷缓存

```sh
ROOT=/home/kaichao/packfs-ec-test
S=25
SHARD_MAX=$((100 * 1000000000))
SRC=$ROOT/source/S${S}g
CASE=$ROOT/cases/S${S}g-8p4
DS_DB=$CASE/dataset.db
SHARD_ROOT=$CASE/shard
ARC_ROOT=$CASE/arcset
META=$CASE/meta
PG_URL='postgres://packfs:changeme@127.0.0.1:55432/packfs_ec?sslmode=disable'

# 在 dcu 宿主机执行；不要在容器内执行。
cold_start() {
  sync
  echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null
  sleep 2
  echo "$1 $(date +%s%N)" >> "$CASE/logs/events.log"
}
```

### 6.2 生成源数据

```sh
mkdir -p "$CASE"/{logs,meta}
# 在 packfs 仓库根目录执行；也可先把脚本复制到 dcu。
examples/ec-bench/gen-data.sh "$S" "$SRC" \
  | tee "$CASE/logs/generate-data.log"
```

脚本生成 8 个文件，路径符合 arcset DATA shard 命名；BLAKE3 checksum 和实际大小写入 `$SRC/manifest.tsv`。

### 6.3 dataset 计划、pack、import、mark-built

```sh
CREATE_JSON=$(packfs dataset create \
  --root-dir="$SRC" \
  --name="ec-S${S}g-8p4" \
  --dataset-db="$DS_DB" \
  --shard-root="$SHARD_ROOT" \
  --format=bin \
  --shard-max-bytes="$SHARD_MAX" \
  --group-regex='^([0-9]{2})/' \
  --group-index=1 \
  --group-size=1)
SHARD_COUNT=$(printf '%s' "$CREATE_JSON" | jq -r .shard_count)

# group-size=1 保证每个源文件单独成为一个 DATA shard。
# 25/50/100GB 为 8，200GB 为 16；不一致时停止测试。
echo "shard_count=$SHARD_COUNT"
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  packfs shard pack \
    --dataset-db="$DS_DB" \
    --dataset-seq="$seq" \
    --metadata-out="$META/$seq" \
    > "$CASE/logs/pack-$seq.json"
  packfs dataset import-shard \
    --dataset-db="$DS_DB" \
    --metadata-dir="$META/$seq" \
    > "$CASE/logs/import-$seq.json"
done

packfs dataset mark-built --dataset-db="$DS_DB"
```

25/50/100 GB 的源文件本身已经是一个 DATA shard，可以硬链接到 `$SHARD_ROOT/0000.bin` 等计划路径，再用 `shard preload --dataset-seq=N` 代替 `shard pack`：

```sh
packfs shard preload --dataset-db="$DS_DB" --dataset-seq=0 \
  --source-path="$SHARD_ROOT/0000.bin" --metadata-out="$META/0"
packfs dataset import-shard --dataset-db="$DS_DB" --metadata-dir="$META/0"
```

`run-case.sh` 已自动这样做；200 GB 每个源文件拆成两个 shard，必须走 `shard pack`。

### 6.4 arcset 创建、append、import-data-shard

```sh
AS_JSON=$(packfs arcset create \
  --name="ec-S${S}g-8p4-$(date +%s)" \
  --target-root="$ARC_ROOT" \
  --ec=8+4 \
  --groups=1 \
  --layout=raid3 \
  --partition-width=2 \
  --seq-width=3 \
  --partition-capacity=1TB \
  --shard-max-bytes="$SHARD_MAX")
ARCSET_ID=$(printf '%s' "$AS_JSON" | jq -r .arcset_id)

packfs arcset append --id="$ARCSET_ID" --dataset-db="$DS_DB"
DATASET_UID=<dataset_uid>   # dataset create 输出
SHARD_COUNT=<shard_count>   # dataset create 输出
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  packfs arcset import-data-shard --id="$ARCSET_ID" \
    --dataset-uid="$DATASET_UID" --dataset-seq="$seq"
done
```

### 6.5 生成：1 核与默认并发

```sh
# 单核
cold_start gen-1core
GOMAXPROCS=1 packfs shard ec \
  --arcset-id="$ARCSET_ID" \
  --ec-chunk-size=8MiB \
  --metadata-out="$META/ec-1core" \
  > "$CASE/logs/ec-1core.json"

# 默认 24
cold_start gen-default
packfs shard ec \
  --arcset-id="$ARCSET_ID" \
  --ec-chunk-size=8MiB \
  --metadata-out="$META/ec-default" \
  > "$CASE/logs/ec-default.json"

# 导入最后一次生成的 EC 元数据
packfs arcset import-ec --id="$ARCSET_ID" --metadata-dir="$META/ec-default"
```

注意：两次 `shard ec` 写入相同 EC 路径；第二次覆盖第一次，metadata 目录分开保存，最终导入默认并发结果。比较生成时间时以各自日志为准。

### 6.6 校验：1 核与默认并发（旧 RS 实现，历史）

> 以下命令是旧 RS validate，仅作历史记录。目标改为 stripe 级 DATA checksum：`stripe validate --arcset-id=... --group=0 --stripe-seq=N`；EC checksum 在恢复流水线中用 `shard verify --checksum` 单独统计。

```sh
cold_start validate-1core
GOMAXPROCS=1 packfs arcset validate --id="$ARCSET_ID" --stage=all \
  > "$CASE/logs/validate-1core.log" 2>&1

cold_start validate-default
packfs arcset validate --id="$ARCSET_ID" --stage=all \
  > "$CASE/logs/validate-default.log" 2>&1
```

### 6.7 恢复：1 核与默认并发

删除第一个 DATA shard；坐标假设为 group=0、stripe=0、pos=0。200 GB 档有 2 个 stripe，第一轮只恢复 stripe 0 的 pos 0。

```sh
# 先定位实际路径，避免依赖 shard 文件名
LOST_PATH=$(packfs shard path \
  --arcset-id="$ARCSET_ID" \
  --group=0 --stripe-seq=0 --pos=0 --json \
  | jq -r '.[0].replicas[] | select(.available) | .path' | head -1)
rm -f "$LOST_PATH"

cold_start recover-1core
GOMAXPROCS=1 packfs shard recover \
  --arcset-id="$ARCSET_ID" \
  --group=0 --stripe-seq=0 --pos=0 \
  --target=data \
  --ec-chunk-size=8MiB \
  --metadata-out="$META/recover-1core" \
  > "$CASE/logs/recover-1core.json"
packfs arcset import-shard --id="$ARCSET_ID" --metadata-dir="$META/recover-1core"

# 再次删除，跑默认并发
rm -f "$LOST_PATH"
cold_start recover-default
packfs shard recover \
  --arcset-id="$ARCSET_ID" \
  --group=0 --stripe-seq=0 --pos=0 \
  --target=data \
  --ec-chunk-size=8MiB \
  --metadata-out="$META/recover-default" \
  > "$CASE/logs/recover-default.json"
packfs arcset import-shard --id="$ARCSET_ID" --metadata-dir="$META/recover-default"

# 最终校验
packfs arcset validate --id="$ARCSET_ID" --stage=all
```

恢复前必须确认 `shard path` 返回的路径可用；恢复后用 manifest 校验对应源文件的 BLAKE3 checksum。

注意：`shard recover` 默认把重建文件写到 arcset root 下的 logical_path，再由 `arcset import-shard` 登记为新副本；它不回写 dataset shard 目录。测试直接使用这个恢复副本进行校验即可。

## 7. 指标与采集方法

### 7.1 指标

每个操作记录：

- wall clock（秒）。
- user CPU、sys CPU、CPU 利用率。
- 峰值 RSS（`VmHWM`）。
- 逻辑读/写字节：`/proc/<pid>/io` 的 `rchar`、`wchar`。
- 物理读/写字节：`/proc/<pid>/io` 的 `read_bytes`、`write_bytes`。
- 设备读写字节：`/proc/diskstats` 的 sector 计数。
- I/O 带宽：字节数 / wall time。
- 输出文件数、大小、`b3sum`。
- 退出码、错误日志。

### 7.2 采集方式

dcu 没有 `iostat`/`pidstat`，在容器内用轻量 wrapper 采样：

```sh
GOMAXPROCS=1 packfs shard ec ... &
pid=$!
start=$(date +%s%N)
peak=0
while kill -0 "$pid" 2>/dev/null; do
  hwm=$(awk '/VmHWM/{print $2}' /proc/$pid/status 2>/dev/null)
  [ -n "$hwm" ] && [ "$hwm" -gt "$peak" ] && peak=$hwm
  ts=$(date +%s)
  awk -v ts="$ts" '{print ts, $14, $15}' /proc/$pid/stat 2>/dev/null \
    >> "$CASE/logs/cpu-$pid.log"
  grep -E '^(rchar|wchar|read_bytes|write_bytes)' /proc/$pid/io \
    >> "$CASE/logs/io-$pid.log" 2>/dev/null
  sleep 1
done
wait "$pid"
end=$(date +%s%N)
```

- `VmHWM` 是进程峰值 RSS；采样间隔 1 秒。
- `/proc/<pid>/io` 的 `read_bytes`/`write_bytes` 是实际块设备 I/O，能区分 page cache 命中。
- `rchar`/`wchar` 是逻辑读写字节，用于计算应用层吞吐。
- `/proc/diskstats` 在宿主机采集，记录 `sda` 的读写 sector 增量；其他容器可能有少量干扰。
- 结果写入每档的 `results.csv`，原始采样写入 `logs/`。

### 7.3 结果字段

```text
size_gb,total_input_gb,operation,gmp,wall_s,user_s,sys_s,cpu_pct,peak_rss_mib,
rchar_gb,wchar_gb,read_bytes_gb,write_bytes_gb,read_mbps,write_mbps,status,notes
```

## 8. 初始结果

> 以下为空表，实测后填写；不预填数字。

### 8.0 5GB 预检（2026-12-05，dcu）

8 × 5GB，总输入 39.603GB；8+4；机械盘 RAID；`shard preload` 准备 DATA。12 项全部 `ok`，最终 `arcset validate --stage=all` 为 `ok`；两种模式的恢复 checksum 均为 `27c3dacccd4a86e827485bc3ba7503a8d2a17d5c047111887af772e2c71a3029`，与 manifest 一致。

| 模式 | 操作 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读(MB/s) | 写(MB/s) |
|---|---|---:|---:|---:|---:|---:|---:|
| stream | gen | 1 | 563.2 | 73.1 | 112.2 | 70.3 | 35.4 |
| stream | gen | 默认 | 541.7 | 82.5 | 132.3 | 73.1 | 36.8 |
| stream | validate | 1 | 608.6 | 91.0 | 290.0 | 97.7 | 0.0 |
| stream | validate | 默认 | 475.4 | 101.3 | 312.7 | 125.1 | 0.0 |
| stream | recover | 1 | 330.7 | 48.0 | 212.4 | 164.9 | 15.0 |
| stream | recover | 默认 | 323.4 | 57.8 | 226.2 | 168.3 | 15.3 |
| legacy | gen | 1 | 289.4 | 37.6 | 226.1 | 136.7 | 68.9 |
| legacy | gen | 默认 | 257.5 | 51.6 | 242.9 | 153.8 | 77.4 |
| legacy | validate | 1 | 598.0 | 90.4 | 290.1 | 99.5 | 0.0 |
| legacy | validate | 默认 | 479.7 | 100.4 | 307.7 | 123.8 | 0.0 |
| legacy | recover | 1 | 317.7 | 41.0 | 210.3 | 171.8 | 15.6 |
| legacy | recover | 默认 | 302.0 | 47.3 | 230.5 | 180.8 | 16.4 |

5GB 预检结论与 25GB 对比一致：

- stream EC 生成在 1 核/默认下分别慢 **1.95x/2.10x**，峰值 RSS 约为 legacy 的 **50%/54%**。
- validate 走旧路径，两种模式基本一致；recover 慢约 **4%/7%**，但 stream 少读约 5GB。
- stream 默认并发相对 1 核只快约 4%，说明旧 SHA-256 的 EC 输出 checksum 仍是串行瓶颈（历史）；默认 24 核没有带来线性收益。
- dcu 的 Xeon E5-2620 v2 不支持 SHA-NI/AVX2；按生成差值折算，旧 SHA-256 写时约 70MB/s，是当时的主要瓶颈（历史）。
- 因此 5GB 可作为后续改动的快速回归；正式参数结论仍以 25GB 为准。
- P1 并行 hash 的目标、P1a/P1b 方案和验收标准见 [local-io.md 5.4](local-io.md#54-哈希并行)。

### 8.0.1 P1a 并行 hash 5GB 实测（2026-12-05，dcu）

同一 5GB 数据、8+4、机械盘 RAID；仅替换 `EncodeStripeStreamingHashed` 为 P1a 并行输出写+hash 路径。

| 模式 | 操作 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读(MB/s) | 写(MB/s) |
|---|---|---:|---:|---:|---:|---:|---:|
| P1a | gen | 1 | 526.6 | 73.7 | 114.2 | 75.2 | 37.9 |
| P1a | gen | 默认 | 299.2 | 161.3 | 130.7 | 132.2 | 66.3 |
| P1a | validate | 1 | 642.2 | 90.4 | 290.0 | 92.6 | 0.0 |
| P1a | validate | 默认 | 475.3 | 100.0 | 311.6 | 125.1 | 0.0 |
| P1a | recover | 1 | 312.1 | 50.7 | 212.3 | 174.5 | 15.9 |
| P1a | recover | 默认 | 302.6 | 62.1 | 253.1 | 179.7 | 16.4 |

> 说明：默认 gen 的原始 `results.csv` 中 CPU/rchar 为 0，是因为容器退出时产生了一条全零采样，聚合时被当成最后一条；该值已按 `samples-gen-default.csv` 的首尾非零样本重算，`run-case.sh` 已修复该聚合问题。

P1a 结论：

- 默认 gen 从旧 stream 的 541.7s 降到 **299.2s**，降低 **44.8%**；相对 legacy 257.5s 只慢 **16.2%**。
- 1 核 gen 为 526.6s，与旧 stream 的 563.2s 基本持平；P1a 不改变 1 核的串行 checksum 限制。
- 默认 gen CPU 从旧 stream 的 82.5% 升到 **161.3%**，说明 4 个 EC 输出 hash 已经实际并行。
- 峰值 RSS 130.7MiB，低于 legacy 242.9MiB。
- validate/recover 与旧 stream 基本一致；恢复 checksum 仍与 manifest 一致。
- P1a 已达到 300–340s 的目标，**P1b 暂不触发**。

### 8.0.2 P1a 25GB 实测（2026-12-05，dcu）

与 5GB 相同的 8+4、机械盘 RAID、preload 准备；25GB 档完整跑完，6 项全部 `ok`，最终 validate `ok`，恢复 checksum `3cfceba61754a3eda9f713c1abf400de8beca5009cc5ef789549f72c7053e35a` 与 manifest 一致。

| 模式 | 操作 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读(MB/s) | 写(MB/s) |
|---|---|---:|---:|---:|---:|---:|---:|
| P1a | gen | 1 | 2623.0 | 74.0 | 114.1 | 75.6 | 38.1 |
| P1a | gen | 默认 | **1485.3** | 166.4 | 132.8 | 133.5 | 67.3 |
| P1a | validate | 1 | 3084.7 | 92.1 | 289.7 | 106.0 | 0.0 |
| P1a | validate | 默认 | 2270.0 | 106.0 | 303.4 | 137.1 | 0.0 |
| P1a | recover | 1 | 1561.8 | 51.8 | 214.3 | 174.9 | 16.0 |
| P1a | recover | 默认 | 1522.8 | 61.4 | 228.1 | 179.4 | 16.4 |

25GB 结论：

- 默认 gen 从旧 stream 的 2724.5s 降到 **1485.3s**，降低 **45.5%**；相对 legacy 1327.4s 只慢 **11.9%**。
- 5GB P1a 默认 gen 299.2s，按 5 倍折算约 1496s；25GB 实际 1485.3s，线性扩展良好。
- 1 核 gen 2623.0s，比旧 stream 2826.3s 略低，属于同一串行路径的波动。
- 默认 CPU 166.4%，说明多输出 hash 并行；RSS 132.8MiB，低于 legacy。
- validate 旧 RS 实现仍包含 DATA 重复读，2270.0s；该结果只作历史。2026-12-06 起 validate 改为逐 shard checksum，不做 RS，见 [../design/validate.md](../design/validate.md)。
- recover 1561.8/1522.8s，默认并发相对 1 核提升有限，符合单输出 I/O bound 判断。该表是旧的全 survivor 路径；后续最小 survivor + 并行 reader 已降到 1039.6s（8MiB）/1013.2s（64MiB），见 [benchmark.md](benchmark.md)。
- P1a 25GB 达标，**P1b 暂不触发**。

### 8.1 生成 `stripe ec`

| S/文件 | 总输入 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读带宽(MB/s) | 写带宽(MB/s) | 状态 |
|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 25 GB | 200 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 25 GB | 200 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |

### 8.2 校验数据面 `shard verify --plan`（旧 RS 实现，历史）

| S/文件 | 总输入 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读带宽(MB/s) | 状态 |
|---:|---:|---:|---:|---:|---:|---:|---|
| 25 GB | 200 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 25 GB | 200 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 |

### 8.3 恢复一个 DATA shard

| S/文件 | 总输入 | GOMAXPROCS | wall(s) | CPU% | 峰值 RSS(MiB) | 读带宽(MB/s) | 写带宽(MB/s) | checksum |
|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 25 GB | 200 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 25 GB | 200 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 50 GB | 400 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 100 GB | 800 GB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 1 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |
| 200 GB | 1.6 TB | 24 | 待填 | 待填 | 待填 | 待填 | 待填 | 待填 |

## 9. 结果分析

> 实测后填写。分析至少回答：

1. 生成、校验、恢复分别用 1 核还是多核更快；CPU 利用率是否真的上来；单个 EC 操作内部是否值得启用多线程。
2. 瓶颈是 RS 编码、内存分配/GC、机械盘 RAID 缓存/寻道，还是 NVMe 带宽。
3. 25/50/100 GB 单 stripe 与 200 GB 双 stripe 的差异。
4. 峰值 RSS 是否符合 `(k+m) × chunk` 的理论量级；是否有额外分配；多个实例并发时内存如何叠加。
5. 读带宽和写带宽是否接近设备上限；是否存在大量非顺序 I/O；RAID 写缓存是否掩盖了真实写入。
6. 恢复是否因为 `target=all` 的重复校验而明显变慢。
7. 结果是否受 page cache 和 RAID 缓存影响；冷/热缓存差异。
8. k+m：4+2、8+2、8+4 的吞吐差异中，多少来自 k、多少来自 m；空间利用率、编码 CPU、内存和恢复读取量如何权衡。
9. 下游磁带：m 带来的校验开销 `m/(k+m)` 是否可接受；8+6 是否只在明确需要 6 重容错时才有意义。
10. 单节点多实例：2 实例的聚合吞吐、CPU 利用率、内存和 RAID 队列是否线性；瓶颈在哪一项资源。
11. 吞吐效率：输入 GB/s、输出 GB/s、每核吞吐、每 GiB 内存吞吐、每实例吞吐。
12. 机械盘 RAID 与 NVMe 的最优 chunk、并发度和实例数是否不同；差异有多大。

## 10. 流式 EC 优化建议

> 先根据第 9 章结果选择，不预先改代码。

候选优化点：

1. **chunk buffer 复用**
   - `legacy` 的 `EncodeStripeStreaming` 每个 chunk 重新分配 `(k+m)` 个 buffer；`stream` 已改为预分配/复用。
   - 对比两种模式的峰值 RSS 和 GC；如果 `stream` 仍高于理论量级，再检查额外分配。

2. **chunk 大小**
   - 默认 8 MiB；如果 wall time 中 syscall/分配占比高，测 16/32 MiB。
   - 如果内存峰值敏感，测 4 MiB；不要在没有数据前改默认值。
   - 机械盘 RAID 和 NVMe 的最优 chunk 可能不同，不能直接复用。

3. **读写重叠**
   - 当前是“读 k 个 shard → 编码 → 写 m 个 EC 文件”串行。
   - 如果 CPU 等待 I/O、读带宽和写带宽没有重叠，考虑流水线或并发读写；机械盘 RAID 上必须验证寻道和缓存影响。

4. **库内并行度**
   - 当前 `reedsolomon.New` 可能已经使用多核。
   - 根据 `GOMAXPROCS=1` 与默认的差异，决定是否暴露 worker 参数或调整库选项。
   - 单操作多线程会放大每个 stripe 的内存占用，必须同时约束 `(k+m) × chunk × worker`。

5. **多 stripe 并行**
   - 200 GB 档有 2 个 stripe；当前 `ecbuild.EC` 串行处理。
   - 如果单 stripe 已受 CPU 限制且多 stripe 有可用核，考虑 worker 池；机械盘 RAID 上先测并行是否降低总吞吐。

6. **恢复重复校验**
   - `shard recover --target=all` 在重建后会再次调用 `VerifyStripeStreaming`。
   - 如果恢复是 I/O 瓶颈，评估是否允许调用方关闭二次校验，或只校验重建 shard。

7. **校验路径**
   - 当前 `arcset validate` 使用固定 `ec.DefaultChunkSize`，且按 stripe 串行；目标拆成 `validate-plan`、`shard verify --plan`、`import-validation`。
   - 如果数据面校验是主要瓶颈，再考虑暴露 chunk/worker，并把验证计划分片给多个 worker/实例。

8. **内存上限与 buffer 生命周期**
   - 预分配并复用 `(k+m)` 个 chunk buffer，避免每个 chunk 重新分配。
   - 限制并发 stripe/worker 数，按 `(k+m) × chunk × worker` 估算峰值。
   - 避免整 shard/整 stripe 读入内存；恢复路径避免重复全量校验。
   - 需要时再评估 `GOGC`、`GOMEMLIMIT` 或显式内存预算。

9. **介质差异**
   - 机械盘 RAID 重视大顺序 I/O、控制器写缓存和队列深度；并发过高可能增加寻道和缓存抖动。
   - NVMe 更适合较高并发和较小 chunk；瓶颈可能转到 RS 计算、内存带宽和 CPU。
   - 不要只依据 RAID 写缓存下的结果定默认参数；需要区分缓存命中和真实落盘。

10. **k+m 与磁带开销**
    - 4+2/8+2 只做 25 GB 最小对比；不铺全档位。
    - 以 `m/(k+m)` 评估磁带开销；8+6 只在明确需要 6 重容错时分析，不进入第一轮。
    - m>6 超出当前 m 限制，不纳入方案。

## 11. 后续配置优化

> 以下为决策框架，待实测验证；不是已定结论。

### 11.1 k+m 选择

- 默认仍以 8+4 为基线：66.7% 空间利用率，容忍 4 个故障。
- 4+2：与 8+4 同为 66.7% 利用率，但容忍 2 个故障；内存、编码 CPU 和恢复读放大更低，适合内存受限、恢复吞吐优先的场景。
- 8+2：80% 利用率，容忍 2 个故障；适合磁带空间敏感、可靠性要求不高的场景，但恢复仍需读 8 个 shard。
- m=6：只在明确需要 6 重容错时评估；8+6 的校验开销 42.9%，对磁带不友好。若必须 m=6，应同时增大 k 控制利用率，例如 12+6 为 66.7%，但条带、内存和恢复成本更高。
- m=8 超出当前 m 限制，不纳入任何方案。
- 实测只做 25 GB 档的 `4+2`、`8+2` 最小 L 形对比；不跑 8+6、不跑 4+2/8+2 全档位。

### 11.2 机械盘 RAID

- 默认 chunk 8 MiB；如果 RAID 缓存/寻道导致小 I/O 放大，再评估 16/32 MiB。
- 单实例优先；多 stripe/多实例只有在实测证明总吞吐提升时启用。
- 记录 RAID 级别、条带宽度、写缓存和 BBU 状态；没有这些信息，不把结果外推到其他 RAID。
- 写缓存可能掩盖真实写入；关键结论要结合 `sync` 后磁盘统计和恢复读。

### 11.3 NVMe

- NVMe 单独测，不直接复用机械盘 RAID 的 chunk、并发和实例数。
- NVMe 上优先验证更多 stripe/实例是否能提高聚合吞吐；如果 CPU 或内存带宽先饱和，就停止增加并发。
- 第一版只在 25 GB 档用 8+4 做介质对比，不重复四档全矩阵。

### 11.4 单节点多实例

- 每实例内存至少按 `(k+m) × chunk × 并发 stripe 数` 估算，再预留 Go runtime、page cache 和 SQLite/PG 开销。
- 实例数取 CPU、内存、磁盘队列三者的最小值：

```text
实例数 ≈ min(
  CPU cores / 每实例有效核数,
  可用内存 / 每实例峰值内存,
  磁盘可持续吞吐 / 每实例吞吐
)
```

- 机械盘 RAID 上盲目增加实例可能降低总吞吐；NVMe 上才更可能接近线性。
- 只做 2 实例的聚合吞吐验证；不做 1/2/4/8 全矩阵。

### 11.5 停止规则

- 追加实验没有 ≥10% 的吞吐或内存收益，停止扩展。
- 没有明确瓶颈，不增加新配置。
- 不测 8+6、m>6、400 GB。
- 不把未测配置写成实测结论。
- 400 GB 在流式 pack 基线完成后单独评估，不混入第一轮。

## 12. 复现与附录

### 12.1 dcu 工作目录

```text
/home/kaichao/packfs-ec-test/
├── arcsets/                     # 原始 arcset 布局源数据
├── source/                      # 硬链接 staging，排除 manifest/log
├── cases/S*g-8p4/               # dataset.db、shard、arcset、meta、logs、results.csv
├── run-all.status               # 后台队列状态
├── run-all.log                  # 后台队列日志
└── run-all.nohup.log
```

PostgreSQL 数据在 Docker volume `packfs-ec-pgdata`，不使用本地 `pg/` 目录。

### 12.2 依赖

- CLI/WebUI 镜像：`packfs/webui:local`（内含 `packfs` CLI）或 `packfs/cli:latest`；可用 `PACKFS_CLI_IMAGE` 覆盖。
- PostgreSQL：`packfs/database:local`，容器 `packfs-ec-pg`，端口 55432；每档使用独立数据库 `packfs_ec_s<size>`。
- 脚本：`examples/ec-bench/setup.sh`、`run-case.sh`、`run-all.sh`。
- 数据生成：宿主机 `openssl`、`b3sum`。
- 监控：`/proc`、`/proc/diskstats`、`sudo drop_caches`。

### 12.3 原始记录

每个 case 的 `logs/<run-id>/` 保存：

```text
dataset-create.json / .err
pack-N.json / .err          # 200GB 或 --no-preload
preload-N.json / .err       # 25/50/100GB 默认
import-N.json / .err
arcset-create.json / .err
arcset-append.json / .err
import-data-shard-N.json / .err
gen-1.stdout.log / .stderr.log
gen-default.stdout.log / .stderr.log
validate-1.stdout.log / .stderr.log
validate-default.stdout.log / .stderr.log
recover-1.stdout.log / .stderr.log
recover-default.stdout.log / .stderr.log
samples-*.csv
events.log
shard-path.json / .err
validate-final.json / .err
```

`results.csv` 在 case 根目录，包含 wall time、CPU、RSS、逻辑/物理 I/O、磁盘统计、状态和恢复 checksum。

### 12.4 清理

```sh
bash examples/ec-bench/run-case.sh <25|50|100|200> --cleanup
```

- 每档测试完成后删除 `dataset`、`shard`、`arcset`、`meta`，保留 `logs` 和 `results.csv`。
- 源文件在该档全部测试完成后删除。
- 400 GB 档暂不生成。
