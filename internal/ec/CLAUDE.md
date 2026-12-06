# EC 包说明

> 权威设计见 `docs/design/ec-streaming.md` 和 `docs/design/arcset-lifecycle.md`。本文件只记录包边界与当前调用方。

## 职责

Reed-Solomon 纠删码的流式编码、恢复和校验。k 为数据块数，m 为校验块数；工程约束 `k ≤ 24`、`m ∈ {0,2,4,6}`、`k+m ≤ 24`。

## 当前 API

| 函数 | 用途 |
|------|------|
| `ParseConfig` | 解析 `k` / `k+m` |
| `EncodeStripeStreaming` | 旧编码路径，按 chunk 从 k 个 DATA 文件生成 m 个 EC 文件 |
| `EncodeStripeStreamingHashed` | 新编码路径，复用 buffer 并在写时计算每个 EC SHA |
| `VerifyStripeStreaming` | 按 chunk 校验条带 |
| `VerifyStripeStreamingHashed` | 同一次读取中校验条带并计算 DATA SHA-256，供 validate 去重读使用 |
| `ReconstructStripeStreaming` | 旧重建路径，按 chunk 重建缺失 DATA/EC |
| `ReconstructStripeStreamingHashed` | 新重建路径，写时 SHA，期望值一致后才发布 |
| `ValidateChunkSize` | 校验 chunk 大小，默认 8MiB |

流式 API 不把整条带读入内存，内存约 `(k+m) × chunk`。`legacy` 路径保留用于性能对比；新代码默认使用 `Hashed` 版本。

## 调用方

- `internal/ecbuild`：`shard ec` / `shard pad` 数据面，输出文件和 TSV。
- `internal/recoverec.RunData`：`shard recover` 数据面。
- `internal/validate`、`internal/fsck`：条带校验。

## 旧 API

`EncodeStripe` / `ReconstructStripe` / `VerifyStripe` 和 `PlanStripes` 属于旧实现，仅供测试兼容；新代码不要调用。

## 命名与布局

EC/PAD 文件名、0-based stripe/pos、partition 计算和 PAD 复用规则见 `docs/design/arcset-lifecycle.md`；本包不决定 placement，只接收最终文件路径。
