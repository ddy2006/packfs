# Validate 完整性校验设计

> 状态：目标设计（2026-12-06）；当前代码仍是旧的整 arcset + RS 校验，待按本文修改。
> 范围：stripe 级 DATA 校验、dataset 级 shard 校验流水线、失败后的 EC 加载与恢复。
> 关联：[arcset-lifecycle.md](arcset-lifecycle.md)、[ec-streaming.md](ec-streaming.md)、[fuse.md](fuse.md)、[../data-plane/workloads.md](../data-plane/workloads.md)、[../data-plane/profiles.md](../data-plane/profiles.md)、[../data-plane/benchmark.md](../data-plane/benchmark.md)。

## 1. 结论

- `arcset validate` 只校验一个 stripe 的 DATA shard，不再支持 `--stage`，也不读取 EC。
- 一个 stripe 是 `k+m` 个位置；DATA 校验只读其中 `k` 个 DATA 位置。PAD 位置只查存在性和 `size=0`。
- 命令参数：`--id`、`--group`（缺省 0）、`--stripe-seq`（必填）。
- 校验失败返回失败的 shard 数量和位置；整个 arcset 的校验由外部流水线按 stripe 循环调用。
- EC shard 不在 `arcset validate` 中预校验；恢复时按需从 offline 介质取回，用 `shard verify` 校验 EC SHA，集齐 k 个有效 survivor 后启动恢复。
- RS 只用于 `shard ec` 编码和 `shard recover` 重建；validate 不做 RS，也没有 `--deep`。

## 2. 不变量

1. `packed` 的 DATA 和 EC shard 必须有 SHA-256；PAD 是 0 字节定义文件，没有 SHA。
2. DATA shard 生成后不再修改；dataset mark-built 后冻结。
3. EC 与 DATA 同批生成；PAD 复用触发 stripe 重算时，旧 EC 行删除并置 `parity_degraded=true`，新 EC 导入后更新 SHA。
4. validate 的期望 SHA 来自当前元数据，不从文件内容重新生成。
5. 恢复输出在发布前与期望 SHA 比较；不一致不得写入最终路径。

在这些不变量下，DATA SHA 有效即表示 DATA 是生成时的字节；EC 是否可用由恢复时的 `shard verify` 判断。

## 3. `arcset validate`

```sh
packfs arcset validate --id=ID [--group=0] --stripe-seq=N
```

- `--group`：分区组，缺省 0。
- `--stripe-seq`：条带序号，必填。
- 没有 `--stage`，没有 `--ec-chunk-size`，没有“整个 arcset”模式。
- 只读该 stripe 的 DATA 位置：
  - 真实 DATA：存在、大小、SHA-256；
  - PAD：存在、`size=0`。
- 不读 EC；不校验 EC 与 DATA 的关系。
- 不更新 arcset 的全局 `status` / `health` / `parity_degraded`；只返回本 stripe 结果。
- 失败时返回失败 shard 数量、位置和原因；成功返回 `failed=0`。
- 整个 arcset 是流水线：外部按 group/stripe 循环调用，汇总每个 stripe 的 `failed`。

结果示例：

```json
{
  "arcset_id": 1,
  "group": 0,
  "stripe_seq": 3,
  "data_shards": 8,
  "failed": 1,
  "failures": [
    {"pos": 2, "logical_path": "00/003D-...", "status": "sha_mismatch"}
  ]
}
```

## 4. 失败后的 EC 加载与恢复

`arcset validate` 只回答“DATA 是否完整”。如果 `failed > 0`，进入恢复流水线，而不是在 validate 里预校验全部 EC：

1. 统计该 stripe 的有效 DATA shard；无效 DATA 不作为 survivor。
2. 如果有效 DATA 已 ≥ k，直接恢复缺失 DATA。
3. 如果有效 DATA < k，按需从 offline 介质取回 EC shard；每次取回后调用 `shard verify` 校验 EC SHA。
4. 丢弃 SHA 失败或不可读的 EC；继续取回，直到有效 survivor（有效 DATA + 有效 EC）≥ k。
5. 调用 `shard recover`（或 arcset 恢复编排）重建缺失 DATA；输出 SHA 与期望值比较，失败不发布。
6. 如果所有可获取 EC 都无效，有效 survivor < k，恢复失败。

这样 EC 的校验成本只在真正需要恢复时发生；正常 DATA 完整时完全不读 EC。

## 5. `shard verify`

`shard verify` 是数据和 EC 的 shard 级校验原语：

- `--dataset-db`：校验 dataset 的 DATA shard。
- `--arcset-id`：校验 arcset 的 DATA/EC/PAD shard。
- 默认只检查副本可用性和大小；`--checksum` 计算 SHA-256。
- DATA/EC 比较 SHA；PAD 只检查 `size=0`。
- 只接受 `state=online` 的 replica；`offline`、`kind=offline` 返回 `NEED_STAGE`；`staging` 建议跳过，等 promote 后再校验。
- 按 `priority` 顺序尝试 replica；第一个 SHA 失败时继续尝试下一个 online replica，只要有一个通过，shard 有效；失败 replica 单独报告。
- 不写 dataset/PG health；只输出结果。

`dataset validate` 不是新命令，而是流水线功能：

1. 用 `dataset list-shards` 或 `shard verify --dataset-db` 枚举 DATA shard；
2. 对每个 shard 调用 `shard verify --checksum`；
3. 汇总每个 shard/replica 的结果；
4. 不修改 dataset 状态（dataset 已冻结）。

`dataset list-shards` 只列元数据，不读文件、不算 SHA，不能替代校验。

## 6. PAD、offline 和副本

- PAD 是 0 字节定义文件，没有 SHA；validate 只查存在性和大小。
- `offline` / `kind=offline` 不可读，不能作为有效 survivor；报告 `NEED_STAGE`。
- `staging` 副本可能未完成，不作为可校验副本；等 promote 到 `online`。
- 多副本按 `priority` 选择；`t_shard_replica.priority` 已存在，不需要新增排序字段。
- 一个 shard 至少一个 online replica 通过才有效；失败副本逐个报告。

## 7. health/status 的边界

`arcset validate` 只校验 DATA，不能据此宣称整个 arcset 的冗余已验证：

- DATA 全有效：只能表示 `data_valid=true`，不能表示 EC 全部有效。
- EC 状态由 `parity_degraded`（EC 缺失/已知损坏）和恢复时的 `shard verify` 表达。
- `status=completed` 的语义需要拆分：
  - 方案 A：`completed` 只表示 DATA 完整；EC 验证状态单独记录；
  - 方案 B：`completed` 仍要求 EC 已验证，需要单独的 parity 校验/恢复验收步骤。
- 在方案确定前，`arcset validate` 不应更新全局 `status=completed` 或 `health=ok`。
- 全量汇总由外部流水线完成；单 stripe 校验只返回本 stripe 结果。

## 8. 成本

8+4、每个 shard 100GB：

```text
arcset validate 每个 stripe：读 D=800GB，不读 E
恢复时按需读 EC：每取回一个 EC 读 100GB；最坏 m 个
```

正常路径不产生 EC 读取；只有 DATA 失败且有效 DATA < k 时才加载 EC。

## 9. 代码差距（待改）

- `arcset validate` 仍接受 `--stage=data|ec|all` 和 `--ec-chunk-size`，并按整个 arcset 循环。
- `stage=ec` 仍读 `D+E` 做 RS；`stage=all` 仍读 `D+E` 做 DATA SHA + RS。
- validate 遇到第一个错误即返回，无法返回失败 shard 数量。
- validate 仍更新全局 `health`/`status`。
- `shard verify` 默认 `--checksum=false`，只取第一个 available replica，且不检查大小。
- `fsck --ec` 仍调用 `VerifyStripeStreaming`。
- 没有按 stripe 的 `--group` / `--stripe-seq` 校验入口。

代码修改顺序建议：

1. `arcset validate` 收敛为 stripe 级 DATA-only，增加 `--group`/`--stripe-seq`，去掉 `--stage`/`--ec-chunk-size`；
2. 返回失败 shard 数量，不更新全局 health/status；
3. `shard verify` 支持 EC/PAD、大小、多副本回退和逐 replica 结果；
4. 恢复流水线按需取 EC、用 `shard verify --checksum` 校验，集齐 k 个 survivor 后恢复；
5. `fsck --ec` 改为 EC SHA + PAD 大小；
6. 再确定 `completed` / `health` 的拆分语义。
