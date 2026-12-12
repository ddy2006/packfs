# 数据面执行模型

> 状态：初稿。
> 范围：preload、EC gen、validate、recover 的执行流水线、I/O 与计算重叠、worker/队列、背压、缓存模式和观测指标。
> **2026-12-12 checksum 变更**：算法已从 SHA-256 改为 BLAKE3-256；文中标注 SHA-256 的实测数字保留为历史基线，当前并发模型见 [local-io.md](local-io.md) 和 [../design/checksum.md](../design/checksum.md)。
> 关联：[workloads.md](workloads.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)、[../design/ec-streaming.md](../design/ec-streaming.md)、[../design/validate.md](../design/validate.md)。

本文回答“这些操作在进程内怎么跑”：读、checksum、RS、写如何组织，计算和 I/O 如何重叠，什么时候加 worker，什么时候加并发反而更慢。字节模型见 [workloads.md](workloads.md)；流式原语和 buffer/checksum 细节见 [local-io.md](local-io.md)。

## 1. 核心判断

I/O 是主线，但计算不是附属品。执行时间应同时受两个预算约束：

```text
I/O 预算     = 读写字节 / 对应拓扑和读写比例的包络带宽
计算预算     = checksum 字节 / checksum 吞吐 + RS 字节 / RS 吞吐
```

- HDD RAID：I/O 预算通常更大，计算多数能被 I/O 覆盖；但 1 核 checksum、串行 RS 仍可能拖慢整体。
- HDD JBOD：磁盘并行度提高后，checksum/RS 可能先饱和；计算变成主瓶颈。
- NVMe：I/O 更快，CPU、内存带宽、checksum/RS 往往是上限。

所以执行模型必须做两件事：

1. 让 I/O 尽量顺序、有界、少流。
2. 让计算与 I/O 重叠，并在计算成为瓶颈时能独立扩展。

## 2. 时间模型

完全不重叠时：

```text
T_op ≈ T_read + T_hash + T_rs + T_write
```

完全流水线化时：

```text
T_op ≈ max(T_read, T_hash + T_rs, T_write) + 启动/收尾
```

实际执行介于两者之间，中间是队列等待、buffer 不足、CPU 抢占和磁盘抖动。

判断瓶颈：

```text
I/O 利用率     = T_io_busy / T_op
计算利用率     = T_compute_busy / T_op
流水线重叠率   = 1 - (T_op - max(T_io, T_compute)) / T_op
```

- I/O 和计算都低于 70%：说明流水线有气泡，先查 buffer、队列和调度。
- I/O 接近 100%，计算较低：I/O 瓶颈，减少字节或换拓扑。
- 计算接近 100%，I/O 较低：计算瓶颈，增加并行或换更快 checksum/RS。

## 3. 执行流水线

### 3.1 阶段

统一抽象为：

```text
Reader -> Chunk queue -> Compute -> Writer
```

- `Reader`：每个 shard 一个顺序 reader；HDD 用阻塞 `pread`，NVMe 可用异步读。
- `Chunk queue`：有界队列；队列深度决定预读窗口。
- `Compute`：checksum、RS encode/verify/reconstruct；worker 池。
- `Writer`：每个输出一个 writer；写时 checksum；原子发布。

不同操作只替换 compute 和 writer：

| 操作 | Reader | Compute | Writer |
|---|---|---|---|
| preload | 每个 shard 一个 | checksum | 无（硬链接）或 copy |
| EC gen | k 个 DATA reader | RS encode + EC checksum | m 个 EC writer |
| validate | 每个 DATA shard 一个 | DATA BLAKE3 checksum | 无 |
| recover | k 个 survivor reader | RS reconstruct + checksum | 1 个 writer |

### 3.2 有界队列与 buffer

不要为每个 chunk 新建大 buffer。推荐：

```text
buffer pool: (k+m) × chunk × stages
stages: reader 预读 + compute 当前 + writer 待写
```

- HDD：队列深度 1–2 个 chunk，避免把读请求推得太远，破坏顺序性。
- NVMe：可以更深，但要受内存和 CPU 限制。
- 64MiB chunk × 12 shard ≈ 768MiB 单层；三层就会超过 2GB，必须显式预算。
- 只在 writer 完成后归还 buffer；不要让 compute 和 writer 同时持有同一块。

### 3.3 背压

必须有背压，不能无限起 goroutine：

- reader 队列满时阻塞读。
- compute 队列满时阻塞 reader。
- writer 慢时阻塞 compute。
- 出错时取消整个 pipeline，清理 `.tmp`，不发布最终文件。

HDD 上背压尤其重要；过多在途请求会增加寻道和缓存抖动。

## 4. 计算负载

### 4.1 checksum

- BLAKE3-256 是 Merkle 树哈希，库在单次 `Write` 足够大时会自动多核并行；单文件不需要外层拆段。
- 多个独立输出仍可并行：EC gen 的 m 个 EC、validate 的多个 DATA shard、preload 的多个 shard。
- EC 的 m 个 writer 本身已经并发，使用 serial-hash 模式避免每个 hasher 再开 worker 池；单输出操作（preload/copy/pack/recover）使用默认并行哈希。
- 文件级哈希统一使用 8 MiB 读块；`io.Copy` 默认 32 KiB 会让 BLAKE3 退化为单线程。
- 历史 SHA-256 单链约 70–90MB/s 的数字只作旧基线；BLAKE3 需在目标硬件重新实测。

执行建议：

- EC gen：m 个 EC 输出各一个 hasher，和写并行；并发输出使用 serial-hash 模式。
- validate：每个 DATA shard 一个 hasher；可以按 shard 并行，但要受 I/O 和内存约束。
- recover：只有一个输出，hash 与写重叠即可。
- preload：每个 shard 一个 hasher；多 shard 可并行，但 HDD 上限制并发。

### 4.2 RS 计算

- `Encode`：k 个 DATA 生成 m 个 EC；计算量随 m 增长。
- `Verify`：k+m 个 shard 校验；计算量和 k+m 相关。
- `Reconstruct`：k 个 survivor 重建 1 个输出；只有一个输出，不能按输出并行，但可以按 chunk 并行。

执行建议：

- RS 计算按 chunk 独立，适合 worker 池；但 chunk 顺序要和 I/O 顺序协调。
- HDD 上不要为了 RS 并行把读顺序打乱；用有界窗口。
- JBOD/NVMe 上可以增加 chunk 在途数，让 RS 和 checksum 并行。
- RS 库内部可能已有并行；先用 `GOMAXPROCS=1` 和默认对比，确认库的实际并行度，再决定是否加应用层 worker。

### 4.3 计算与 I/O 的重叠

以 EC gen 为例：

```text
read DATA chunk k 个
  -> RS encode
  -> EC checksum + write m 个
  -> 同时预读下一个 chunk
```

关键点：

- 读下一 chunk 与当前 chunk 的 RS/checksum/写重叠。
- EC 写和 EC checksum 可以放在 writer 内完成，避免再遍历一遍 buffer。
- DATA checksum 如果要做，和 RS encode 并行；不要串行再加一遍。
- 如果读比计算快，队列会满，背压会自然限制预读。
- 如果计算比读快，读成为瓶颈，增加 worker 无意义。

以 `stripe validate` 为例：

```text
k DATA readers -> DATA checksum -> no writer
```

- 只读该 stripe 的 DATA；不读 EC。
- shard 可以并行，但 HDD 上按设备限制在 2–3 路，不按 CPU 核数放大。
- 结果按 shard 收集，返回失败 shard 数量；不更新全局 health。

### 4.4 什么时候计算会成为瓶颈

用 25GB、8+4 的校准值说明：

- gen 默认 1485s，CPU 166%，I/O 聚合约 201MB/s；I/O 是主瓶颈，但 1 核 gen 2623s，说明旧 SHA-256 串行会显著拖慢（历史）。
- validate 只做 DATA BLAKE3 checksum，不做 RS；单文件由 BLAKE3 自动并行，多 shard 仍可并行。HDD 上通常是读带宽限制，不是 CPU；JBOD/NVMe 上多 shard checksum 可能先饱和。
- recover 最小 survivor + 并行 reader：HDD 25GB/64MiB 1013s，读写合计约 220MB/s，CPU 4%、iowait 28%，仍是 I/O 主导；p419 NVMe 同规模 33s，CPU 5%–6%、iowait 1.4%，瓶颈已转向 RS/流水线。
- JBOD 若达到 1.8–2.4GB/s 聚合，8 路旧 SHA-256 DATA checksum 在 70–90MB/s/链下只有约 560–720MB/s，计算会先于磁盘饱和（历史）。
- NVMe 上更明显；旧 SHA-256 在没有 SHA-NI 时，CPU 很容易成为瓶颈。

判断规则：

```text
如果 T_compute > T_io：
  增加计算并行、降低 chunk、使用更快的 BLAKE3/RS 路径，或减少 hash 字节。
如果 T_io > T_compute：
  优化读顺序、减少流数/字节、调整 chunk；不要盲目加 worker。
```

计算 worker 不要无条件吃满所有 CPU 核。NVMe/JBOD 上要给内核块层、中断处理和 I/O 完成留 1–2 个核；否则 checksum/RS 会把 I/O 延迟推高，吞吐反而下降。HDD 上计算通常有富余，重点是不要让计算打乱读顺序。

## 5. 并发模型

### 5.1 HDD RAID

- 一个操作内部保持 k/k+m 路顺序流；不要再叠加多个操作实例。
- 队列深度 1–2；checksum 读取 buffer 8MiB 起步，按设备调整。
- compute worker 数量以“能覆盖 I/O 等待”为准，不按 24 核放大。
- validate 每个 DATA shard 只读一次，不需要跨 shard cache；`O_DIRECT`/`fadvise` 可按设备选择。
- 如果 I/O 已接近同比例包络（HDD RAID 约 280–520MB/s），优先减少字节，而不是加并发。

### 5.2 HDD JBOD

- 每个 shard 映射到独立磁盘；reader 数约等于 k 或 k+m。
- 同一 stripe 的 shard 必须尽量分散到不同盘；否则并发退化为单盘。
- compute 池按 CPU/checksum 能力设置；CPU 可能先饱和。
- 单流 preload/copy 仍受单盘限制，不会因 JBOD 变快。
- 需要设备级 placement 和故障域；没有 placement 的 JBOD 只是“更大的单盘”。

### 5.3 NVMe

- 使用异步 I/O/`io_uring`、`O_DIRECT`、深队列。
- chunk 可以更小（1–8MiB），在途 chunk 更多。
- compute 并行度按 CPU 核数、BLAKE3 自动并行、RS 库并行度设置。
- 多 stripe/多实例可以并行；但要防止 CPU 和内存带宽饱和。
- 不能复用 HDD 的“少流、大块”参数。

## 6. 操作执行计划

### preload

```text
reader(s) -> checksum worker(s) -> metadata
```

- 同文件系统硬链接，不写数据。
- 每个 shard 一个 checksum 链；多 shard 可并行，HDD 限制 2–3 路。
- 如果后面紧跟 EC gen，评估把 checksum 合并到 gen 的首次读，避免读两遍。
- 不要为 preload 引入 RS 或额外 copy。

### EC gen

```text
k readers -> RS encode -> m EC hashers -> m writers
```

- 读 DATA、RS 编码、EC checksum、写 EC 流水线化。
- P1a 的 m 个输出 worker 继续保留；不要退回串行 hash。
- HDD 上 12 路流已经是自然并发，不再叠加第二个 gen。
- JBOD 上按盘分布 reader/writer；compute 池独立。
- DATA checksum 如果用于首次构建校验，和 RS encode 并行，不增加读。

### validate

```text
k DATA readers -> DATA checksum -> no writer
```

- `stripe validate` 只针对一个 stripe 的 DATA；`--group` 缺省 0，`--stripe-seq` 必填。
- 每个 DATA shard 只读一次，不做 RS，也不需要跨阶段 page cache。
- 结果：失败 shard 数量、位置和原因；成功 `failed=0`。
- 不更新全局 health/status；全量由外部按 stripe 循环。
- DATA 失败后，恢复流水线按需取 EC，用 `shard verify --checksum` 校验，集齐 k 个 survivor 后恢复。

### recover

```text
k survivor readers -> RS reconstruct -> output checksum -> writer
```

- 只读 k 个 survivor；丢失 DATA 时选 7 DATA + 1 EC。
- 输出只有一个，checksum 与写重叠；不要额外全量读回校验。
- `target=data` 不重建 EC；`target=all` 才写全部缺失输出。
- JBOD 上 survivor 分散到不同盘；HDD 上 9 路以内。

## 7. 缓存与 I/O 模式

| 操作 | 建议 |
|---|---|
| preload | 顺序读；不需要长期缓存；可 `fadvise(SEQUENTIAL)` |
| EC gen | HDD RAID 可 buffered；JBOD/NVMe 倾向 `O_DIRECT` |
| validate | 每个 DATA shard 只读一次，不依赖跨 shard 缓存；按设备选择 buffered / `O_DIRECT` |
| recover | 一次性读 survivor，`O_DIRECT`/`fadvise` |

- `O_DIRECT` 需要对齐；chunk 和 offset 按设备块大小对齐。
- `posix_fadvise(SEQUENTIAL)` 可以帮助顺序读；`DONTNEED` 可在读完后释放缓存。
- tmpfs 只用于小元数据/临时文件；不要把百 GB shard 写入 tmpfs 再复制到 HDD。

## 8. 观测指标

每个操作至少记录：

- 读/写字节、逻辑读、实际读盘。
- 各阶段耗时：read wait、checksum、RS、write wait。
- I/O 利用率、计算利用率、流水线重叠率。
- 队列深度、在途 chunk 数。
- 峰值 RSS、buffer pool 使用量。
- CPU 用户/系统时间、GOMAXPROCS、checksum/RS worker 数。
- page cache 命中：`rchar` 与 `read_bytes` 的差值。

只有 wall/CPU 总量不够；没有阶段数据，无法判断是 I/O 等计算，还是计算等 I/O。

## 9. 调优顺序

1. 先测硬件包络和 CPU 包络（checksum、RS）。
2. 再减少字节：recover 最小 survivor、validate 每 shard 只读一次、避免重复 checksum。
3. 再做流水线：buffer 复用、读写重叠、有界队列。
4. 再加计算并行：EC 输出 hash、RS worker、DATA hash。
5. 最后调 chunk、`O_DIRECT`、队列深度和多实例。
6. 每一步都用“有效带宽/包络”和“计算利用率”验证；没有 ≥10% 收益就停止。

## 10. 失败与边界

- 读失败/短读：取消 pipeline，不发布输出。
- checksum 不一致：不 `Commit`，删除临时文件。
- validate 的 checksum 不一致：记录 shard/replica，继续检查同组其他 shard，最后汇总。
- 磁盘满/`fsync` 失败：清理 `.tmp`，返回错误。
- CPU 被其他任务抢占：降低 worker 或队列深度，避免 I/O 队列抖动。
- 取消/超时：关闭 reader/writer，等待 worker 退出，避免 goroutine 泄漏。

## 11. 待确认

1. RS 库在 dcu 上的实际并行度和单核吞吐；需要独立 microbenchmark。
2. BLAKE3 在目标 CPU 上的收益；是否需要调整读块和 EC serial-hash 参数。
3. HDD JBOD 的每盘队列深度和 placement；当前 dcu 只有 RAID。
4. `O_DIRECT` 在 HDD RAID、JBOD、NVMe 上的实际收益和对齐要求。
5. stripe 级 DATA validate 在 HDD/JBOD/NVMe 上的并发默认值和结果聚合方式。
6. 200GB 多 stripe 是否并行，以及并行度对 HDD/JBOD/NVMe 的影响。
7. 单节点多实例的 CPU/内存/磁盘配额；HDD 上是否完全不值得。
8. network I/O 进入后，执行模型如何增加远端 reader/writer 和重试。
