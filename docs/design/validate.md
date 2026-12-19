# Validate 完整性校验设计

> 状态：2026-12-07 已实现：stripe 级 DATA 校验、`shard verify`、`stripe recover`、`arcset complete`、`fsck --ec`。
> 范围：stripe 级 DATA 校验、dataset 级 shard 校验流水线、失败后的 EC 加载与恢复。
> 关联：[arcset-lifecycle.md](arcset-lifecycle.md)、[ec-streaming.md](ec-streaming.md)、[fuse.md](fuse.md)、[../data-plane/workloads.md](../data-plane/workloads.md)、[../data-plane/profiles.md](../data-plane/profiles.md)、[../data-plane/benchmark.md](../data-plane/benchmark.md)。

## 1. 结论

- `stripe validate` 只校验一个 stripe 的 DATA shard，不再支持 `--stage`，也不读取 EC。
- 一个 stripe 是 `k+m` 个位置；DATA 校验只读其中 `k` 个 DATA 位置。PAD 位置只查存在性和 `size=0`。
- 命令参数：`--arcset-id`、`--group`（缺省 0）、`--stripe-seq`（必填）。
- 校验失败返回失败的 shard 数量和位置；整个 arcset 的校验由外部流水线按 stripe 循环调用。
- EC shard 不在 `stripe validate` 中预校验；恢复时按需从 offline 介质取回，用 `shard verify --checksum --group/--stripe-seq` 校验 EC checksum，集齐 k 个有效 survivor 后启动恢复。
- `completed` 由 `arcset complete` 的元数据完整性检查显式设置；stripe validate 不更新全局状态。
- RS 只用于 `stripe ec` 编码和 `stripe recover` 重建；validate 不做 RS，也没有 `--deep`。

## 2. 不变量

1. `packed` 的 DATA 和 EC shard 必须有 BLAKE3 checksum；PAD 是 0 字节定义文件，没有 checksum。
2. DATA shard 生成后不再修改；dataset mark-built 后冻结。
3. EC 与 DATA 同批生成；目标槽位替换 PAD 触发 stripe 重算时，旧 EC 行删除并置 `ec_state=stale`；新 EC 导入后置 `ec_state=ready` 并更新 checksum。
4. validate 的期望 checksum 来自当前元数据，不从文件内容重新生成。
5. 恢复输出在发布前与期望 checksum 比较；不一致不得写入最终路径。

在这些不变量下，DATA checksum 有效即表示 DATA 是生成时的字节；EC 是否可用由恢复时的 `shard verify` 判断。

## 3. `stripe validate`

```sh
packfs stripe validate --arcset-id=ID [--group=0] --stripe-seq=N
```

- `--group`：分区组，缺省 0。
- `--stripe-seq`：条带序号，必填。
- 没有 `--stage`，没有 `--ec-chunk-size`，没有“整个 arcset”模式。
- 只读该 stripe 的 DATA 位置：
  - 真实 DATA：存在、大小、BLAKE3 checksum；
  - PAD：存在、`size=0`。
- 不读 EC；不校验 EC 与 DATA 的关系。
- 不更新 arcset 的全局 `status` / `health`；`parity_degraded` 是查询时由 stripe 派生的展示字段。只返回本 stripe 结果。
- 失败时返回失败 shard 数量、位置和原因；成功返回 `failed=0`。
- 整个 arcset 是流水线：外部按 group/stripe 循环调用，汇总每个 stripe 的 `failed`。
- 全量 DATA 校验完成后，由 `arcset complete` 检查布局完整性并置 `completed`；validate 本身不改变状态。

结果示例：

```json
{
  "arcset_id": 1,
  "group": 0,
  "stripe_seq": 3,
  "data_shards": 8,
  "failed": 1,
  "failures": [
    {"pos": 2, "logical_path": "00/003D-...", "status": "checksum_mismatch"}
  ]
}
```

## 4. 失败后的 EC 加载与恢复

`stripe validate` 只回答“DATA 是否完整”。如果 `failed > 0`，进入恢复流水线，而不是在 validate 里预校验全部 EC：

1. 统计该 stripe 的有效 DATA shard；无效 DATA 不作为 survivor。
2. 如果有效 DATA 已 ≥ k，直接恢复缺失 DATA。
3. 如果有效 DATA < k，按需从 offline 介质取回 EC shard；每次取回后调用 `shard verify --checksum --group/--stripe-seq` 校验 EC checksum。
4. 丢弃 checksum 失败或不可读的 EC；继续取回，直到有效 survivor（有效 DATA + 有效 EC）≥ k。
5. 调用 `stripe recover` 按 stripe 重建缺失 DATA；输出 checksum 与期望值比较，失败不发布。
6. 如果所有可获取 EC 都无效，有效 survivor < k，恢复失败。

这样 EC 的校验成本只在真正需要恢复时发生；正常 DATA 完整时完全不读 EC。

### 4.1 `stripe recover`

`stripe recover` 是上述流水线的条带级数据面入口，参数与 `stripe validate` 对齐：

```sh
packfs stripe recover --arcset-id=ID [--group=0] --stripe-seq=N \
  [--ec-chunk-size=8MiB] [--output-dir=DIR] [--metadata-out=DIR]
```

- 以该 stripe 的 k+m 个位置为基本单元；`--group` 缺省 0，`--stripe-seq` 必填。
- 对 DATA/EC 校验大小和 BLAKE3 checksum，对 PAD 校验 `size=0`；无效 DATA 不作为 survivor。
- 选出 k 个有效 survivor，一次重建该 stripe 所有坏 DATA；输出 checksum 与元数据不一致时不发布。
- 只重建 DATA。EC 修复用 `stripe ec --group/--stripe-seq` 重新生成，再 `arcset import-parity`。
- 不写 PG；输出 `shards.tsv` + `replicas.tsv`，由 `arcset import-recovered --metadata-dir` 导入。
- 不更新全局 `status`/`health`。

成本：恢复前先校验 k+m 个位置（读一遍 D+E），再用 k 个 survivor 重建（再读一遍 k 个）。恢复是低频路径，优先正确性；正常校验路径仍只读 DATA。

## 5. `shard verify`

`shard verify` 是数据和 EC 的 shard 级校验原语：

- `--dataset-db`：校验 dataset 的 DATA shard。
- `--arcset-id`：校验 arcset 的 DATA/EC/PAD shard；支持 `--group` / `--stripe-seq` / `--pos` 过滤。
- 默认只检查副本可用性和大小；`--checksum` 计算 BLAKE3 checksum。
- DATA/EC 比较 checksum；PAD 只检查 `size=0`。
- 只接受 `state=online` 的 replica；`offline` 状态、`node` 非本节点和 `object` URI 返回 `NEED_STAGE`；`staging` 建议跳过，等 promote 后再校验；无可用副本记录时按规范路径回退。
- 按 `priority` 顺序尝试 replica；第一个 checksum 失败时继续尝试下一个 online replica，只要有一个通过，shard 有效；失败 replica 单独报告。
- 不写 dataset/PG health；只输出结果。

`dataset validate` 不是新命令，而是流水线功能：

1. 用 `dataset list-shards` 或 `shard verify --dataset-db` 枚举 DATA shard；
2. 对每个 shard 调用 `shard verify --checksum`；
3. 汇总每个 shard/replica 的结果；
4. 不修改 dataset 状态（dataset 已冻结）。

`dataset list-shards` 只列元数据，不读文件、不算 checksum，不能替代校验。

## 6. PAD 与副本

- PAD 是 0 字节定义文件，没有 checksum；validate 只查存在性和大小。
- 旧 `kind=offline` 记录已移除并忽略；`node` 非本节点/`object` URI 等不可用位置报告 `NEED_STAGE`，存在规范路径时回退。
- `staging` 副本可能未完成，不作为可校验副本；等 promote 到 `online`。
- 多副本按 `priority` 选择；`t_shard_replica.priority` 已存在，不需要新增排序字段。
- 一个 shard 至少一个 online replica 通过才有效；失败副本逐个报告。

## 7. completed、health 与 export

`stripe validate` 只校验 DATA，不宣称整个 arcset 的冗余已验证，也不更新全局状态：

- DATA 全有效只表示本 stripe 的 DATA 有效；EC 状态由查询时派生的 `parity_degraded` 和恢复时的 `shard verify` 表达。
- 单 stripe `validate` 不更新 `status` / `health`；全量汇总由外部流水线完成。
- `completed` 表示**布局完整、可导出**，由 `arcset complete --id` 显式设置，不表示全量 checksum/EC 校验通过。
- `arcset complete` 只读 PG 元数据，不读 shard 文件：
  - 至少一个 stripe；每个 dataset 的 DATA 行数与 relation 的 `shard_count` 一致；
  - DATA 行有 checksum、stripe 归属和 pos；
  - `m>0` 时每个 stripe 的 k+m 位置齐全，DATA/EC checksum 非空，PAD `file_size=0`；
  - `m=0` 时只检查现有 DATA 行，不要求最后 stripe 填满。
- `complete` 不修改 `health`；`parity_degraded` 由 stripe 查询时派生，不落库。`health` 由全量校验/恢复编排维护。
- `arcset export` 只要求 `status=completed`；manifest 带出 `health`/`parity_degraded`，export 是快照，不是验收。

## 8. 成本

8+4、每个 shard 100GB：

```text
stripe validate 每个 stripe：读 D=800GB，不读 E
恢复时按需读 EC：每取回一个 EC 读 100GB；最坏 m 个
```

正常路径不产生 EC 读取；只有 DATA 失败且有效 DATA < k 时才加载 EC。

## 9. 实现状态

目标设计（待代码迁移）：

- `stripe validate` 只接受 `--arcset-id`、`--group`（缺省 0）、`--stripe-seq`（必填）；无 `--stage`、无 `--ec-chunk-size`。
- 只读该 stripe 的 DATA/PAD 位置，返回失败 shard 数量和位置，不写 PG。
- `stripe recover` 按 stripe 恢复全部坏 DATA，输出元数据供 `arcset import-recovered` 导入。
- `arcset complete` 按 stripe 检查 full + `ec_state=ready`；不读 shard、不改 `health`。

当前代码：

- 数据面使用 `stripe pad/ec/validate/recover`，控制面使用 `arcset import-parity/import-recovered`。
- `shard verify` 支持 DATA/EC/PAD、大小、PAD `size=0`、多副本 priority 回退和逐 replica 结果。
- `fsck --ec` 使用 EC checksum + PAD 大小，不调用 `VerifyStripeStreaming`。
- WebUI 的 `stripe.validate` 步骤和 REST 端点按 stripe 执行。
- `arcset complete` 按 `t_stripe` / `v_stripe` 检查 full、EC 行数和 `ec_state=ready`。
- `arcset export` 只要求 `status=completed`。
