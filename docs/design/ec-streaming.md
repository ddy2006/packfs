# EC 流式编解码

> 解决 100GB 级 shard 的 EC 编码/恢复/校验内存问题。`internal/ec/stream.go` 已实现分块流式 API，并由 `internal/ecbuild`、`internal/recoverec.RunData` 使用；validate/fsck 改为 checksum 校验后，不再使用 RS Verify。
>
> 2026-12-06 起，validate 只校验 shard checksum，不做 RS；设计见 [validate.md](validate.md)。本文第 5 节已按新语义更新。

## 实现状态（2026-12）

- 已实现 `EncodeStripeStreaming`、`ReconstructStripeStreaming`、`VerifyStripeStreaming`，默认 chunk 8MiB。
- 数据面：`stripe ec` / `stripe pad` 负责编码和 PAD，`stripe recover` 负责 DATA 恢复；元数据由 `arcset import-parity` / `arcset import-recovered` 写入。
- 一次调用只处理一个 stripe；并行由外部按 stripe 调度。
- `VerifyStripeStreaming` / `VerifyStripeStreamingHashed` 仍保留兼容测试；validate/fsck 不再调用。
- 旧非流式 API 不再作为新调用路径。

## 1. 目标与约束

- 单 shard 目标 100GB；k ≤ 24，m ∈ {0,2,4,6}，`k+m ≤ 24`。
- 编码/恢复/校验不得把整条带读入内存。
- 内存上限与 `(k+m) × chunk_size` 成正比，默认 chunk 8–16MiB。
- 保持 RS 数学不变：对 shard 的同一字节位置做线性组合，因此可以按 chunk 独立编码。
- `m=0` 时不做 EC，直接完成数据校验。

## 2. 参数

| 参数 | 缺省 | 说明 |
|------|------|------|
| `--ec-chunk-size` | 8MiB | 单次 RS 编码块大小；允许 1–64MiB |

内存估算（k=8, m=4, chunk=8MiB）：约 `12 × 8MiB = 96MiB`，加文件缓冲；chunk=16MiB 约 192MiB。

## 3. 编码流程

输入：同一条带的 k 个 data shard（按 `t_shard_replica` 解析到的路径）和 m 个 EC 目标路径。

1. 打开 k 个 data shard，取得各自 `file_size`；`padded_size = max(file_size)`。
2. 创建 m 个 EC 文件（先写 `<path>.tmp`），截断到 0。
3. 循环 `offset = 0, chunk, 2*chunk, ... < padded_size`：
   - `n = min(chunk, padded_size - offset)`。
   - 从每个 data shard 读取最多 `n` 字节；不足部分补零，得到 k 个长度为 `n` 的 buffer。
   - 调用 `reedsolomon.Encode`，得到 m 个长度为 `n` 的 parity buffer。
   - 依次追加写入 m 个 EC 临时文件。
4. 最后一块按 `n = padded_size - offset` 编码并写入，EC 文件大小精确等于 `padded_size`，不按 chunk 向上取整。
5. 对每个 EC 临时文件 `fsync` 后 `rename` 到最终路径；失败保留临时文件供重试。
6. DATA shard 不重写；PAD 只在缺失数据位置生成 0 字节文件。

- EC 文件大小 = `padded_size`；DATA shard 的 `original_size` / `padded_size` 写入 PG 的 `metadata`。
- 同一 stripe 重跑覆盖同名临时/最终文件，幂等。

## 4. 恢复流程

输入：同一条带 k+m 个位置，缺失位置为空；至少 k 个可用。目标设计 `stripe recover` 只重建 DATA。

1. 校验 k+m 个位置，选出 k 个有效 survivor；无效 DATA/EC 不作为 survivor。
2. 对全部坏 DATA 创建临时文件；EC 不重建。
3. 循环 chunk：
   - `n = min(chunk, padded_size - offset)`。
   - 从打开的 survivor 读取 `n` 字节；未打开的缺失位置 buffer 填零；DATA 末尾不足补零。
   - 调用 `reedsolomon.Reconstruct` 重建缺失的 `n` 字节块。
   - 只将目标 DATA 位置的块写入临时文件。
4. 最后一个 chunk 按 `original_size` 截断。
5. 每个重建文件完成后 `fsync` + `rename`；对 DATA 计算 BLAKE3 checksum，必须与 PG 记录的 `checksum` 一致，否则失败。
6. checksum 不更新；数据面 `stripe recover` 只写重建文件和 TSV，元数据由 `arcset import-recovered` 更新；`stripe validate` 只报告 stripe 级 DATA 结果。
7. EC 修复走 `stripe ec`：重新生成全部 m 个 EC，再由 `arcset import-parity` 更新元数据。

`recoverec.RunData` 已删除；恢复统一为 `stripe recover`，只重建 DATA。

## 5. 校验流程

`stripe validate` 只校验一个 stripe 的 DATA shard，不做 RS，也不读 EC；完整语义见 [validate.md](validate.md)。

1. 按 `--arcset-id`、`--group`（缺省 0）和 `--stripe-seq` 定位一个 stripe。
2. 对 k 个 DATA 位置流式计算 BLAKE3 checksum，与 PG 中的期望值比较；PAD 只检查存在和 `size=0`。
3. 失败返回失败 DATA shard 数量、位置和原因；不更新全局 health/status。
4. 整个 arcset 由外部按 stripe 循环校验。
5. EC shard 在恢复时按需取回，用 `shard verify --checksum` 校验 EC checksum；有效 survivor ≥ k 后启动恢复。
6. validate 不使用 `reedsolomon.Verify`；RS 只用于编码和恢复。`fsck --ec` 目标改为 EC checksum、PAD 大小校验。

## 6. 与 placement/命名的关系

- `PlanStripes` 需要重写：
  - 0-based `stripe_seq` / `pos`；
  - 使用 partition 目录与 `<seq>D-...` / `<seq>E.<ext>` / `<seq>P.<ext>` 命名；
  - 不再使用旧的 `<stripe>D<position>_` 1-based 命名。
- 编码器只接收最终文件路径；placement 由 `arcset import-data-shard` 在 PG 中记录，恢复的 DATA 由 `arcset import-recovered` 更新，EC/PAD 由 `arcset import-parity` 记录。
- EC/PAD 文件写入对应 partition 目录；PAD 0 字节。

## 7. 失败与恢复

- EC 文件先写 `.tmp`，成功后 rename；失败可重试整条 stripe。
- 不引入 chunk 级断点续传；重试成本由外部调度器控制。
- 若 `padded_size` 或 `original_size` 与 PG 不一致，编码/恢复直接失败，不写最终文件。
- EC 临时文件在 stripe 成功后清理；启动/重试时可清理同名 `.tmp`。

## 8. 代码改造范围

- `internal/ec/stream.go`：流式 API；旧 `internal/ec/encode.go` / `decode.go` 保留兼容测试。
- 调用方：`internal/ecbuild`、`internal/recoverec.RunData` 使用 RS 流式 API；`internal/validate`、`internal/fsck` 目标改为 checksum 校验，不再调用 RS Verify。旧 `internal/makeec`、`internal/recoverec.Run` 已删除。
- 测试：用 2–4GiB 稀疏/生成文件做内存上限测试；用小文件做正确性测试；100GB 场景用 mock/chunk 计数验证不整文件读取。

## 9. 待确认

1. 默认 chunk 固定 8MiB；是否按 `k+m` 自动调整（当前未做）。
2. 数据面 `stripe ec` 一次只处理一个 stripe；并行由外部调度，旧 `makeec` 并行参数未迁移。
3. 旧非流式 API 仅保留测试兼容，后续可删除。
