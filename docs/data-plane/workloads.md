# 数据面操作模型

> 状态：初稿。
> 范围：preload、EC gen、validate、recover 的读写字节、并发流、缓存、CPU 和拓扑模型。pack/unpack/copy 暂不展开。
> 关联：[execution.md](execution.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/ec-streaming.md](../design/ec-streaming.md)、[../design/shard-location.md](../design/shard-location.md)。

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
| `R_sha` | 单条 SHA-256 链的吞吐 |
| `R_rs` | RS 编码/校验/重建的计算吞吐 |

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

8+4 的自然流数是 12：8 个 DATA 读 + 4 个 EC 写；validate 是 12 个读；最小 recover 是 8 个读 + 1 个写。

## 2. 通用执行模型

### 2.1 时间模型

```text
T_op ≈ max(
  B_read / BW_read(N),
  B_write / BW_write(N),
  B_mixed / BW_mixed(N),
  B_hash / R_sha / hash_parallelism,
  B_rs / R_rs
)
```

- `BW_*` 必须用**同拓扑、同读写比例、同流数**的包络值，不能拿单路顺序读的峰值代替。
- HDD 上通常是 I/O 项占主导；JBOD/NVMe 上 CPU/SHA/RS 可能先饱和。
- 任何操作都应该计算 `操作有效带宽 / 包络带宽`，达到 80%–90% 后停止微调。

### 2.2 访问模式

所有 shard 内部都是顺序访问；并发来自多个 shard，不是把单个 shard 拆成随机读。

- `preload`：每个 shard 一条顺序流。
- `EC gen`：k 条 DATA 顺序读 + m 条 EC 顺序写。
- `validate`：每个 shard 一条顺序流；两阶段时先 DATA，再 DATA+EC。
- `recover`：每个 survivor 一条顺序读 + 一条恢复写。

HDD 上“多路顺序流”仍可能破坏顺序性；JBOD 上多路流可以落到不同物理盘；NVMe 上多路流更适合深队列。

### 2.3 缓存模型

page cache 只在“同一数据被再次读取”时有用：

- `preload`：读一次，后续是否复用取决于下一步；不能假设一定缓存。
- `EC gen`：读 DATA、写 EC；写会污染缓存，流式路径不应依赖缓存。
- `validate` 两阶段：第一遍 DATA 读可以为第二遍预热；这是它和去重读的核心差异。
- `validate` 去重读：只读一次，不需要缓存复用；更适合 `O_DIRECT`，避免污染。
- `recover`：survivor 只读一次，不需要缓存。

tmpfs 不是通用缓存：它是显式内存盘，会挤占 page cache，且重启丢失；只适合小元数据、临时索引或特殊流水线，不适合百 GB shard。

### 2.4 CPU 模型

- SHA-256 是单条链；一个文件不能靠多 goroutine 拆段并行。
- 多个独立输出可以并行：EC gen 的 m 个 EC 输出、validate 的 k 个 DATA、preload 的多个 shard。
- RS 编码/校验/重建有自己的并行度；要和 SHA、I/O 分开测。
- 单输出操作（preload 单 shard、copy、pack）受单条 SHA 链限制，不能套 P1a 的多输出 worker 模型。

dcu 的 Xeon E5-2620 v2 无 SHA-NI，单条 SHA 约 70–90MB/s；这是 1 核 gen 慢于 legacy 的主要原因。新 CPU 有 SHA-NI 后，结论会变。

## 3. 操作模型

### 3.1 preload

**输入/输出**

- 同文件系统：把已有 shard 硬链接到计划路径，不复制数据。
- 跨文件系统/JBOD 多挂载点：硬链接不可用，实际是 copy。

**字节**

| 方式 | 读 | 写 | 说明 |
|---|---:|---:|---|
| 硬链接 | `D` | 0 | 只读一遍做 SHA |
| 跨盘 copy | `D` | `D` | 复制 + SHA |

**并发与 CPU**

- 每个 shard 一条顺序流；多 shard 可以并行，但 HDD RAID 建议 2–3 路以内。
- SHA 是单 shard 单链；多 shard 可并行 hash。
- 如果后面马上做 EC gen，preload 的 SHA 与 gen 的读取重复；可以设计“延迟 SHA/合并 SHA”，在 gen 第一次读数据时一起算。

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
- HDD RAID 上 12 路可能已经到平台；JBOD 上应让每个 shard 落到不同盘；NVMe 上可多 chunk/stripe。

**CPU**

- RS 编码：读 `D`，生成 `E`。
- EC SHA：对 `m` 个输出各一条链，可并行。
- 可选 DATA SHA：如果要把首次构建校验融合进 gen，再对 `k` 个 DATA 各一条链。
- 当前 gen 默认 CPU 约 166%，说明 EC 输出 hash 已并行，但 RS/读仍有限。

**缓存**

- 读 DATA 一次、写 EC 一次；不依赖缓存复用。
- HDD RAID 可以 buffered；JBOD/NVMe 倾向 `O_DIRECT`，避免缓存污染。
- 写路径必须 `fsync` + `rename`，写缓存不能掩盖真实落盘。

**优化方向**

- HDD RAID：当前 25GB 默认 gen 约 1485s、聚合 201MB/s，已接近 200MB/s 量级；先确认包络，不继续加并发。
- HDD JBOD：按盘分布 k+m 路；CPU SHA/RS 可能成为新瓶颈。
- NVMe：异步 I/O、多 chunk/stripe、SHA-NI，单独 profile。

### 3.3 validate

validate 有三种常用形态：

1. `stage=data`：只校验 DATA。
2. `stage=ec`：只做 RS 校验。
3. `stage=all`：DATA + EC；有两种读法：
   - 两阶段：先顺序读 DATA 做 SHA，再读 DATA+EC 做 RS。
   - 去重读：一次读 DATA+EC，同时做 SHA 和 RS。

#### 3.3.1 两阶段

```text
逻辑读 = D + (D + E) = 2D + E
实际读盘 ≈ D + max(0, D + E - C_eff)
```

第一遍 DATA 读可能留在 page cache，第二遍再读 DATA 时命中，所以实际读盘可能明显小于逻辑读。

25GB 校准：

```text
D=198GB, E=100GB, C_eff≈185GB
实际读盘 ≈ 198 + (298-185) = 311GB
```

与实测 311GB 吻合。

#### 3.3.2 去重读

```text
逻辑读 = D + E
实际读盘 = D + E
```

不依赖缓存，12 路 shard 全部从磁盘读；HDD 上顺序性更差，但工作集大于缓存时总字节更少。

25GB 校准：

```text
去重读实际读盘 = 298GB
```

与实测 298GB 吻合。

#### 3.3.3 选择模型

忽略 CPU 时：

```text
T_两阶段 ≈ (D + max(0, D + E - C_eff)) / BW_两阶段
T_去重   ≈ (D + E) / BW_去重
```

- 工作集能放进缓存时，两阶段占优：25GB 实测两阶段 2270s，去重 2977s。
- 工作集远大于缓存时，去重占优：两阶段多读一遍 DATA，缓存无法接住。
- 50GB 附近是交叉区，100GB/200GB 需要用实测确认。
- 不能只看逻辑读字节，还要看该读法在 HDD 上的实际带宽。

#### 3.3.4 其他 validate 形态

- `stage=data`：读 `D`，SHA `D`，无 RS；适合单独定位 DATA 损坏。
- `stage=ec`：读 `D+E`，RS 校验；不做 DATA SHA。
- `stage=all` 可以拆成 data/ec 两个数据面任务，但两者都会读 DATA，不能假设拆开一定更快；只有在不同副本/不同介质上并行才有意义。

### 3.4 recover

**当前实现**

丢失 1 个 shard 时读取全部可用 survivor：

```text
读 ≈ (k + m - 1) × S
写 ≈ S
R:W ≈ 11:1（8+4）
```

**最小 survivor**

RS 只需要 k 个 survivor：

- 丢失 DATA：7 个 DATA + 1 个 EC。
- 丢失 EC：8 个 DATA。
- 读 `k × S`，写 `S`，R:W = 8:1（8+4）。

**收益**

25GB 当前 recover 读约 273GB；最小 survivor 约 198GB，读量减少约 27%。按当前 196MB/s 聚合带宽估算，wall 可从 1523s 降到 1100–1200s。

**约束**

- `target=data` 只写丢失的 DATA；`target=all` 会重建所有缺失输出，读放大和写放大都更大。
- 写时 SHA 已存在，提交前比较即可；`target=data` 不需要恢复后的全 stripe 二次校验。
- JBOD 上应让 survivor 分散在不同盘；HDD RAID 上 9 路已接近平台。

## 4. 操作与介质

| 操作 | HDD RAID | HDD JBOD | NVMe |
|---|---|---|---|
| preload | 单流 8–16MiB；多 shard 2–3 路 | 每盘一路；跨盘是 copy | 多流异步，SHA-NI |
| EC gen | k+m 路，8MiB；接近平台就停 | k+m 路按盘分布；CPU 可能先饱和 | 深队列、多 chunk/stripe |
| validate 两阶段 | 小工作集优先；依赖 cache | 不是首选 | 不是首选 |
| validate 去重 | 大工作集；64MiB 或更大 | 12 路按盘分布，`O_DIRECT` | 多 worker、异步 |
| recover | 最小 survivor，9 路 | k+1 路按盘分布 | 异步多流 |

JBOD 的关键判断：

- 单流 preload/copy 仍然只有单盘带宽，不会因 JBOD 变快。
- `gen`/`validate`/`recover` 才能利用多盘并行。
- 12 盘 HDD 理论聚合可达 1.8–2.4GB/s，但单核 SHA 约 70–90MB/s；JBOD 很可能先撞 CPU/SHA，而不是磁盘。
- 必须做 placement：同一 stripe 的 shard 尽量分散到不同物理盘。

NVMe 的关键判断：

- 不能复用 HDD 的“少流、大块”结论。
- 需要 `io_uring`/异步 I/O、`O_DIRECT`、深队列、多 worker。
- CPU、SHA-NI/AVX、内存带宽通常才是上限。

## 5. 校准点

25GB、8+4、HDD RAID、默认并发（详见 [ec-benchmark.md](ec-benchmark.md)）：

| 操作 | 读/写 | wall | 有效带宽 | 说明 |
|---|---|---:|---:|---|
| gen | 198GB / 100GB | 1485s | 201MB/s 聚合 | 接近 HDD 平台 |
| validate 两阶段 | 逻辑 496GB / 磁盘 311GB | 2270s | 137MB/s 磁盘 | 约 185GB cache 命中 |
| validate 去重 64MiB | 298GB / 298GB | 2977s | 100MB/s 磁盘 | 12 路交错读 |
| recover 当前 | 273GB / 25GB | 1523s | 196MB/s 聚合 | 11 survivor |
| recover 最小 | 198GB / 25GB | 待测 | 待测 | 预期 -20%–25% |

这些数字只用于校准模型，不是 workload 结论；50GB/100GB 和 JBOD/NVMe 的结论必须重新测。

## 6. 选择规则（初稿）

```text
preload:
  同文件系统 -> hardlink + SHA
  跨盘 -> copy + SHA
  后面紧跟 EC gen -> 评估合并/延迟 SHA

EC gen:
  HDD RAID -> 1 个操作，8MiB，k+m 路，接近包络就停
  HDD JBOD -> k+m 路按盘分布，CPU 并行 RS/SHA
  NVMe -> 异步、多 chunk/stripe

validate:
  HDD RAID + 小工作集 -> 两阶段
  HDD RAID + 大工作集 -> 去重，64MiB+
  HDD JBOD -> 去重，O_DIRECT
  NVMe -> 去重，多 worker

recover:
  target=data -> 只读 k 个 survivor
  HDD -> 9 路以内
  JBOD/NVMe -> 按盘/队列并行
```

## 7. 对实现的约束

- 分块流式，不整 shard 入内存。
- buffer 复用，内存约 `(k+m) × chunk × workers`。
- 读路径支持 buffered / `O_DIRECT` / `fadvise` 选择。
- 写路径 `.tmp + 写时 SHA + fsync + rename`。
- SHA 不能拆单文件；只并行独立 output。
- 每个操作输出阶段字节和阶段耗时，便于计算效率。
- placement 必须能表达 shard → 设备/节点；JBOD 和远程副本都依赖它。

## 8. 待确认

1. 生产环境 preload 是否总是同文件系统硬链接？跨盘/JBOD 的比例多少？
2. preload SHA 能否与 EC gen 合并，元数据契约是否允许延迟？
3. 自动选择 validate 读法时，`C_eff` 如何取值：`MemAvailable` 比例、配置项还是实测？
4. 50GB/100GB 的两阶段与去重交叉点。
5. 4+2、8+2 对流数、CPU 和恢复读放大的影响。
6. 200GB 多 stripe 是否并行，HDD/JBOD/NVMe 各自怎么选。
7. network I/O 是否进入数据面；若进入，需要单独的 `network-io.md`。
8. pack/unpack/copy 的 workload 模型后续补入本文或单独文档。
