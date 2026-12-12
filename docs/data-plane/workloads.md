# 数据面操作模型

> 状态：初稿。
> 范围：preload、EC gen、validate、recover 的读写字节、并发流、缓存、CPU 和拓扑模型。pack/unpack/copy 暂不展开。
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256；文中标注 SHA-256 的实测数字保留为历史基线，当前模型见 [local-io.md](local-io.md) 和 [../design/checksum.md](../design/checksum.md)。
> 关联：[execution.md](execution.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/ec-streaming.md](../design/ec-streaming.md)、[../design/validate.md](../design/validate.md)、[../design/shard-location.md](../design/shard-location.md)。

本文回答“每个操作搬多少字节、开几路流、读写比例是什么、缓存能不能帮上忙、CPU 要做什么”，不记录完整测试结果。实测数据见 [benchmark.md](benchmark.md) 和 [ec-benchmark.md](ec-benchmark.md)。

## 1. 符号与基本量

| 符号 | 含义 |
|---|---|
| `k` | DATA shard 数 |
| `m` | EC shard 数；`m=0` 表示无 EC |
| `S_i` | 第 i 个 DATA shard 的实际大小 |
| `D` | DATA 总量，`D = Σ S_i` |
| `P` | padded size，`P = max(S_i)` |
| `E` | EC 输出总量，`E = m × P` |
| `W` | 一个 stripe 的总字节，`W = D + E` |
| `C_eff` | 本操作可用的有效 page cache 预算，不等于机器总内存 |
| `N` | 并发 I/O 流数 |
| `R_checksum` | BLAKE3-256 单文件吞吐（库内自动并行） |
| `R_rs` | RS 编码/重建的计算吞吐 |

等长 shard 时：

```text
D = k × S
E = m × S
W = (k + m) × S
```

8+4、每个 shard 约 25GB 时：

```text
D ≈ 198GB
E ≈ 100GB
W ≈ 298GB
```

8+4 的自然流数是 12：8 个 DATA 读 + 4 个 EC 写；validate 是 k 个 DATA 读，EC 在恢复时按需读；最小 recover 是 8 个读 + 1 个写。

## 2. 通用执行模型

### 2.1 时间模型

```text
T_op ≈ max(
  B_read / BW_read(N),
  B_write / BW_write(N),
  B_mixed / BW_mixed(N),
  B_hash / R_checksum / hash_parallelism,
  B_rs / R_rs
)
```

- `BW_*` 必须用**同拓扑、同读写比例、同流数**的包络值，不能拿单路顺序读的峰值代替。
- HDD 上通常是 I/O 项占主导；JBOD/NVMe 上 CPU/checksum/RS（编码/恢复）可能先饱和。
- 任何操作都应该计算 `操作有效带宽 / 包络带宽`，达到 80%–90% 后停止微调。

### 2.2 访问模式

所有 shard 内部都是顺序访问；并发来自多个 shard，不是把单个 shard 拆成随机读。

- `preload`：每个 shard 一条顺序流。
- `EC gen`：k 条 DATA 顺序读 + m 条 EC 顺序写。
- `validate`：每个 stripe 只读 k 个 DATA；EC 不在 validate 中读，恢复时按需读。
- `recover`：每个 survivor 一条顺序读 + 一条恢复写。

HDD 上“多路顺序流”仍可能破坏顺序性；JBOD 上多路流可以落到不同物理盘；NVMe 上多路流更适合深队列。

### 2.3 缓存模型

page cache 只在“同一数据被再次读取”时有用：

- `preload`：读一次，后续是否复用取决于下一步；不能假设一定缓存。
- `EC gen`：读 DATA、写 EC；写会污染缓存，流式路径不应依赖缓存。
- `validate`：每个 shard 只读一次做 checksum，不需要跨 shard 的 cache 复用；`O_DIRECT`/`fadvise` 可按设备选择。
- `recover`：survivor 只读一次，不需要缓存。

tmpfs 不是通用缓存：它是显式内存盘，会挤占 page cache，且重启丢失；只适合小元数据、临时索引或特殊流水线，不适合百 GB shard。

### 2.4 CPU 模型

- BLAKE3-256 是 Merkle 树哈希；单文件在库内自动多核并行，不需要外层拆段。
- 多个独立输出仍可并行：EC gen 的 m 个 EC 输出、validate 的多个 shard、preload 的多个 shard。
- EC 的 m 个 writer 已并发，使用 serial-hash 模式避免 m × GOMAXPROCS 超订；单输出操作使用默认并行 hasher。
- RS 编码/重建有自己的并行度；要和 BLAKE3、I/O 分开测。validate 不使用 RS。

旧 SHA-256 在 dcu 上单链约 70–90MB/s，是历史基线；BLAKE3 需重新实测。

## 3. 操作模型

### 3.1 preload

**输入/输出**

- 同文件系统：把已有 shard 硬链接到计划路径，不复制数据。
- 跨文件系统/JBOD 多挂载点：硬链接不可用，实际是 copy。

**字节**

| 方式 | 读 | 写 | 说明 |
|---|---:|---:|---|
| 硬链接 | `D` | 0 | 只读一遍做 checksum |
| 跨盘 copy | `D` | `D` | 复制 + checksum |

**并发与 CPU**

- 每个 shard 一条顺序流；多 shard 可以并行，但 HDD RAID 建议 2–3 路以内。
- BLAKE3 单文件自动并行；多 shard 仍可并行。
- 如果后面马上做 EC gen，preload 的 checksum 与 gen 的读取重复；可以设计“延迟 checksum/合并 checksum”，在 gen 第一次读数据时一起算。

**优化方向**

- 同文件系统优先硬链接。
- 避免 preload 和 EC gen 各读一遍 DATA。
- JBOD 上要明确“硬链接不可跨挂载点”，跨盘 preload 走 copy 模型。

### 3.2 EC gen

**字节**

```text
读 D，写 E，R:W = D:E
```

8+4 等长 shard 为 2:1；8+2 为 4:1；4+2 为 2:1。

**并发**

- 自然流数 `k + m`。
- 8+4：12 路；4+2：6 路；8+2：10 路。
- HDD RAID 实测 12 路读 356MB/s、写 401MB/s，8 路读 314MB/s；12 路不是平台。JBOD 上应让每个 shard 落到不同盘；NVMe 上可多 chunk/stripe。

**CPU**

- RS 编码：读 `D`，生成 `E`。
- EC checksum：对 `m` 个输出各一个 writer，可并行；并发输出使用 serial-hash 模式。
- 可选 DATA checksum：如果要把首次构建校验融合进 gen，再对 `k` 个 DATA 各一条链。
- 当前 gen 默认 CPU 约 166%，说明 EC 输出 hash 已并行，但 RS/读仍有限。

**缓存**

- 读 DATA 一次、写 EC 一次；不依赖缓存复用。
- HDD RAID 可以 buffered；JBOD/NVMe 倾向 `O_DIRECT`，避免缓存污染。
- 写路径必须 `fsync` + `rename`，写缓存不能掩盖真实落盘。

**优化方向**

- HDD RAID：25GB 默认 gen 1485s、201MB/s；对 2:1 包络 279MB/s 约 72%，仍有约 39% 带宽空间。先查流水线和计算重叠，不先加并发。
- HDD JBOD：按盘分布 k+m 路；CPU checksum/RS 可能成为新瓶颈。
- NVMe：异步 I/O、多 chunk/stripe、BLAKE3，单独 profile。

### 3.3 validate

`stripe validate` 是 stripe 级 DATA 校验，不做 RS，也不预校验 EC。目标设计见 [validate.md](../design/validate.md)。

```sh
packfs stripe validate --arcset-id=ID [--group=0] --stripe-seq=N
```

- `--group` 缺省 0；`--stripe-seq` 必填。
- 只读该 stripe 的 DATA 位置：真实 DATA 校验存在、大小、BLAKE3 checksum；PAD 校验存在、`size=0`。
- 不读 EC；失败返回失败 DATA shard 数量和位置。
- 没有 `--stage`，没有 `--ec-chunk-size`，没有整个 arcset 模式；全量由外部按 stripe 循环。
- 不更新全局 `status`/`health`；单 stripe 结果由编排层汇总。

**字节**

```text
每个 stripe: 读 D，不读 E
全量 arcset: 对所有 stripe 依次读各自的 D
```

**失败后的恢复**

- 有效 DATA 已 ≥ k：直接恢复缺失 DATA。
- 有效 DATA < k：按需从 offline 介质取回 EC，逐个用 `shard verify --checksum` 校验；有效 survivor ≥ k 后启动恢复。
- 条带级入口：

  ```sh
  packfs stripe recover --arcset-id=ID [--group=0] --stripe-seq=N --metadata-out=DIR
  packfs arcset import-recovered --id=ID --metadata-dir=DIR
  ```

- `stripe recover` 校验 k+m 个位置，选出 k 个有效 survivor，一次重建该 stripe 全部坏 DATA；只写文件，元数据由 `import-recovered` 导入。
- EC 修复用 `stripe ec --group/--stripe-seq` 重新生成，再 `arcset import-parity`。
- EC 校验只在恢复需要时发生；正常 DATA 完整时不读 EC。
- 全量 DATA 校验和恢复完成后，`arcset complete` 只检查 PG 布局并置 `completed`；`arcset export` 要求 `completed`。

**dataset 校验**

`dataset validate` 不是命令，是流水线：

1. `dataset list-shards` 或 `shard verify --dataset-db` 枚举 DATA shard；
2. 逐个检查存在、大小、BLAKE3 checksum；
3. 汇总结果；dataset 已冻结，不写状态。

**并发与 CPU**

- 每个 DATA shard 一条顺序流；HDD 上每设备 2–3 路，不按 CPU 核数放大。
- 只有 BLAKE3 checksum，没有 RS；单文件自动并行，多 shard 可并行。

**成本**

8+4、每个 shard 100GB：

```text
每个 stripe: D=800GB
EC 读取: 0；只有恢复且 DATA < k 时按需读，最多 m × 100GB
```

旧 RS validate 读 `D+E`；新模型正常路径只读 `D`，EC 在恢复时按需加载。

### 3.4 recover

**旧实现（legacy / target=all）**

丢失 1 个 shard 时读取全部可用 survivor：

```text
读 ≈ (k + m - 1) × S
写 ≈ S
R:W ≈ 11:1（8+4）
```

**当前实现（target=data/ec）**

RS 只需要 k 个 survivor：

- 丢失 DATA：7 个 DATA + 1 个 EC。
- 丢失 EC：8 个 DATA。
- 读 `k × S`，写 `S`，R:W = 8:1（8+4）。

**收益**

25GB 旧 recover 读约 273GB；最小 survivor 读 198GB，减少约 27%。串行实现 wall 1273.7s，并行 reader 8MiB 降至 1039.6s，64MiB 降至 1013.2s；相对旧 1523s 为 -31.7%/-33.5%。64MiB 读写合计 220.4MB/s，约为 8:1 包络 308MB/s 的 71.6%。队列深度 2 为 993.8s，仅再快 1.9%，未保留。p419 NVMe 64MiB 为 33.0s，约 6.73GB/s，约为包络的 53.5%；8→64MiB 提升约 14%，但队列深度 2 无稳定收益。

**约束**

- `target=data` 只写丢失的 DATA；`target=all` 会重建所有缺失输出，读放大和写放大都更大。
- 写时 checksum 已存在，提交前比较即可；`target=data` 不需要恢复后的全 stripe 二次校验。
- JBOD 上应让 survivor 分散在不同盘；HDD RAID 8:1 包络 308MB/s 是最小 survivor 后的目标上限。当前 `target=data/ec` 已改为 k 读 + 1 写；11 读 + 1 写只保留在 `legacy` 和 `target=all`。

## 4. 操作与介质

| 操作 | HDD RAID | HDD JBOD | NVMe |
|---|---|---|---|
| preload | 单流 8–16MiB；多 shard 2–3 路 | 每盘一路；跨盘是 copy | 多流异步，BLAKE3 |
| EC gen | k+m 路，8MiB；2:1 包络约 279MB/s | k+m 路按盘分布；CPU 可能先饱和 | 深队列、多 chunk/stripe |
| validate | 按 shard 读 checksum，2–3 路 | 按盘分布，2–3 路 | 多 worker、异步 |
| recover | 最小 survivor，9 路 | k+1 路按盘分布 | 异步多流 |

JBOD 的关键判断：

- 单流 preload/copy 仍然只有单盘带宽，不会因 JBOD 变快。
- `gen`/`validate`/`recover` 才能利用多盘并行。
- 12 盘 HDD 理论聚合可达 1.8–2.4GB/s；旧 SHA-256 单核约 70–90MB/s 是历史瓶颈，BLAKE3 需重新测 JBOD 的 CPU 上限。
- 必须做 placement：同一 stripe 的 shard 尽量分散到不同物理盘。

NVMe 的关键判断：

- 不能复用 HDD 的“少流、大块”结论。
- 需要 `io_uring`/异步 I/O、`O_DIRECT`、深队列、多 worker。
- CPU、BLAKE3 并行效率、内存带宽通常才是上限。

## 5. 校准点

25GB、8+4、HDD RAID、默认并发（详见 [ec-benchmark.md](ec-benchmark.md)）：

| 操作 | 读/写 | wall | 有效带宽 | 说明 |
|---|---|---:|---:|---|
| gen | 198GB / 100GB | 1485s | 201MB/s 聚合 | 为 2:1 包络 279MB/s 的 72% |
| validate 旧 RS 两阶段（历史） | 逻辑 496GB / 磁盘 311GB | 2270s | 137MB/s 磁盘 | 旧实现，已被 checksum-only 取代 |
| validate 旧 RS 去重 64MiB（历史） | 298GB / 298GB | 2977s | 100MB/s 磁盘 | 旧实现，已被 checksum-only 取代 |
| recover 旧实现 | 273GB / 25GB | 1523s | 196MB/s 聚合 | 11 survivor |
| recover 最小+并行 8MiB | 198GB / 25GB | 1039.6s | 214.9MB/s 合计 | 冷缓存；8:1 包络 69.8% |
| recover 最小+并行 64MiB | 198GB / 25GB | 1013.2s | 220.4MB/s 合计 | 冷缓存；8:1 包络 71.6% |

这些数字只用于校准模型，不是 workload 结论；50GB/100GB 和 JBOD/NVMe 的结论必须重新测。

## 6. 选择规则（初稿）

```text
preload:
  同文件系统 -> hardlink + checksum
  跨盘 -> copy + checksum
  后面紧跟 EC gen -> 评估合并/延迟 checksum

EC gen:
  HDD RAID -> 1 个操作，8MiB，k+m 路，接近包络就停
  HDD JBOD -> k+m 路按盘分布，CPU 并行 RS/checksum
  NVMe -> 异步、多 chunk/stripe

validate:
  stripe validate 只做 stripe 的 DATA checksum，不做 RS，不读 EC
  --group 缺省 0，--stripe-seq 必填
  HDD RAID -> 2–3 路顺序读
  HDD JBOD -> 按盘分布，2–3 路
  NVMe -> 多 worker、异步
  DATA 失败后，恢复流水线按需取 EC，用 shard verify 校验

recover:
  target=data -> 只读 k 个 survivor
  HDD -> 9 路以内
  JBOD/NVMe -> 按盘/队列并行
```

## 7. 对实现的约束

- 分块流式，不整 shard 入内存。
- buffer 复用，内存约 `(k+m) × chunk × workers`。
- 读路径支持 buffered / `O_DIRECT` / `fadvise` 选择。
- 写路径 `.tmp + 写时 checksum + fsync + rename`。
- BLAKE3 单文件已在库内并行；外层只并行独立 output，不再拆同一文件的 hasher。
- 每个操作输出阶段字节和阶段耗时，便于计算效率。
- placement 必须能表达 shard → 设备/节点；JBOD 和远程副本都依赖它。

## 8. 待确认

1. 生产环境 preload 是否总是同文件系统硬链接？跨盘/JBOD 的比例多少？
2. preload checksum 能否与 EC gen 合并，元数据契约是否允许延迟？
3. validate 结果如何表达：只输出 JSON/TSV，还是同时更新 health；多副本失败如何聚合？
4. validate 在 HDD/JBOD 上的读并发默认值；需要实测确定 2–3 路是否足够。
5. 4+2、8+2 对流数、CPU 和恢复读放大的影响。
6. 200GB 多 stripe 是否并行，HDD/JBOD/NVMe 各自怎么选。
7. network I/O 是否进入数据面；若进入，需要单独的 `network-io.md`。
8. pack/unpack/copy 的 workload 模型后续补入本文或单独文档。
