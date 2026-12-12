# 数据面 I/O

> 状态：初稿；已完成文档重组。现有 [workloads.md](workloads.md)、[execution.md](execution.md)、[profiles.md](profiles.md)、[local-io.md](local-io.md)、[benchmark.md](benchmark.md)、[ec-benchmark.md](ec-benchmark.md)；network-io 待确认范围。
> 关联：[../design/shard-location.md](../design/shard-location.md)（placement）、[../design/ec-streaming.md](../design/ec-streaming.md)（EC 编解码）、[../design/storage-architecture.md](../design/storage-architecture.md)（元数据）、[../design/commands-db.md](../design/commands-db.md)（命令语义）。

## 1. 目标

让 preload、EC gen、validate、recover 在给定硬件上的有效带宽逼近硬件包络，而不是继续对单个参数做点状调优。

核心指标：

```text
操作有效带宽 = 操作实际搬运字节 / wall
包络带宽     = 同拓扑、同读写比例、同流数下的实测上限
效率         = 操作有效带宽 / 包络带宽
```

效率达到 80%–90% 后停止微调；低于 70% 再定位 I/O 结构、缓存、CPU 或 placement。

## 2. 范围

**当前数据面范围**

- 本地磁盘：HDD/SSD/NVMe，RAID/JBOD，文件/块设备。
- 操作：preload、EC gen、validate、recover。
- 缓存：page cache、`O_DIRECT`、`posix_fadvise`、buffer pool；tmpfs 仅作受限手段。
- 执行：流式读写、buffer 复用、读写重叠、有界并发、checksum/RS 计算。
- placement：shard 到设备/节点的映射与故障域。

**条件纳入**

- 网络数据面：NFS/SMB、iSCSI/NVMe-oF、对象存储、远程副本、下游网络传输。
- 若 shard 只在本地、下游由外部系统搬运，网络只属于控制面，不进入数据面包络。
- PostgreSQL/WebUI/调度网络属于控制面，单独测量，不混入数据面结果。

**暂不纳入**

- 磁带库/下游介质硬件。
- FUSE 随机读性能。
- pack/unpack/copy 的独立基准（后续补充）。
- 分布式调度、跨节点一致性。

## 3. 设计原则

1. 先测硬件包络，再优化；没有包络不做参数结论。
2. 减少搬运字节优先于增加并发；HDD 上尤其如此。
3. 本地与网络分开建模、分开测试。
4. 缓存策略按操作区分；不要依赖单一 page cache。
5. JBOD 必须考虑 placement 和故障域；单流操作不会因 JBOD 变快。
6. NVMe 使用异步、多线程模型，不能复用 HDD 参数。
7. 用 profile 选择执行计划，不用一个全局 chunk/并发参数。

## 4. 文档

| 文档 | 内容 |
|------|------|
| [workloads.md](workloads.md) | preload/gen/validate/recover 的读写字节、流数、读写比、缓存与 CPU 模型 |
| [execution.md](execution.md) | 流式、buffer、pipeline、checksum/RS 重叠、并发与背压 |
| [profiles.md](profiles.md) | HDD RAID、HDD JBOD、NVMe 的 profile 与操作选择 |
| [local-io.md](local-io.md) | 本地流式 I/O、buffer、checksum、设备自适应、tmpfs 与基准扩展 |
| [benchmark.md](benchmark.md) | validate/recover/pack/unpack/copy 与原始数据加载实验计划 |
| [ec-benchmark.md](ec-benchmark.md) | 8+4 shard EC 生成/校验/恢复测试口径、SOP 和优化基线 |

待补：

- `network-io.md`：网络数据面（条件纳入；先确认生产是否使用远程 shard/下游传输）。

## 5. 待确认

1. 生产环境中 shard 是否通过网络读取，或 packfs 是否需要主动推送到下游？
2. JBOD 是否作为生产目标；若目标，是否需要设备级 placement 和 anti-affinity？
3. 临时数据丢失可接受时，EC/元数据的保护边界如何定义？
4. NVMe 节点的 CPU、BLAKE3 并行效率、内存带宽规格，决定多线程模型的上限。

## 6. 与 design/ 的关系

- `design/` 回答“系统是什么”：元数据、命令、生命周期、placement、EC 编解码。
- `data-plane/` 回答“数据怎么流、怎么快、怎么适配硬件”。
- placement 的权威定义仍在 [../design/shard-location.md](../design/shard-location.md)；EC 编解码权威在 [../design/ec-streaming.md](../design/ec-streaming.md)。
