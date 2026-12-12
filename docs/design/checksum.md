# checksum 字段与 BLAKE3

> 状态：已实现（2026-12-12）。本文是 checksum 字段命名、哈希算法和库选型的权威定义；实现完成后其他文档以本文为准。

## 决策

1. 所有校验字段统一命名为 `checksum`，不再使用 `sha256`。范围包括 dataset SQLite 的 `t_file` / `t_shard`、PostgreSQL 的 `t_shard`、metadata TSV、CLI/WebUI JSON、`arcset.json`、错误信息和脚本。
2. 校验算法固定为 BLAKE3-256，默认且唯一实现；不保留 SHA-256 双路径，不提供运行时算法选择。
3. `checksum` 存小写 64 位 hex（32 字节摘要）。
4. dataset metadata 与 `arcset.json` 记录 `checksum_algo: "blake3"`，用于自描述；代码不按该字段分支，当前只接受 `blake3`。manifest 因字段改名升版本（v3）。
5. 当前没有存量数据；直接修改 schema baseline，不写迁移、不做旧数据重算。

## 库选型

选用 `lukechampine.com/blake3 v1.5.3`（MIT）：

- 纯 Go，带 AVX-512 / AVX2 / NEON 汇编和纯 Go 回退；本地测试套件通过。
- 本机 i7-9750H、512 MiB 数据、8 MiB 分块实测：`crypto/sha256` 约 0.3 GiB/s；BLAKE3 在 `GOMAXPROCS=1` 时约 2.4 GiB/s，默认多核约 11 GiB/s。
- 备选 `github.com/zeebo/blake3 v0.3.0`（CC0）也通过测试，但本次测试没有多核扩展，不作为默认。

目标硬件（尤其是带 SHA-NI 的服务器）需要重新基准；上面的数字只用于确定量级。

## 并发控制

`lukechampine` **不提供 per-hasher 的 worker 参数**。源码中 `minBufsPerWorker = 2` 表示每个 worker 至少处理 2 个 buffer，不是默认 2 核。实际 worker 数为：

```text
min(缓冲区数 / 2, runtime.GOMAXPROCS(0))
```

因此：

- 单 shard/单 stripe 哈希默认使用 `GOMAXPROCS` 个核心；`GOMAXPROCS=1` 时退化为单线程。
- 并发控制放在进程/作业层：CLI 通过 `GOMAXPROCS` 或限制并发 job；WebUI 保持串行 job。不要同时启动多个会各自吃满 CPU 的哈希作业。
- 文件级哈希统一使用 8 MiB 读块（`shardio.HashFile`）；`io.Copy` 默认 32 KiB 会让 BLAKE3 退化为单线程。
- `stripe ec` 的 m 个输出 writer 已经并发，使用 `shardio.NewAtomicWriterSerialHash` 把 BLAKE3 输入切成 64 KiB 小块，避免 m × GOMAXPROCS 超订；单输出路径使用默认并行 hasher。
- 不在 packfs 内 fork 库或自实现 BLAKE3 树哈希；当前不需要 per-hasher 参数。

## 替换范围

- 生成：`internal/shardio`（`HashWriter`、`HashFile`）、`internal/shard/make_tar.go` / `make_iso.go`、`internal/shardio/pack_legacy.go`、`internal/ec` 编码/重建/校验、`internal/copyops`、`internal/dataset/create.go`（legacy 源文件校验）。
- 校验：`internal/shardverify`、`internal/fsck`、`internal/datasetops`、`internal/validate`、`internal/recoverec`、`internal/ec/verify_hash.go`。
- 元数据：dataset schema、PG schema、`internal/location`、`internal/stripeops`、`internal/export`、`internal/shardmeta`、CLI JSON、WebUI handler/JS。
- 文档/脚本：`docs/design/*`、`examples/astro/*`、`examples/ec-bench/*`；`sha256sum` 改 `b3sum`（或 packfs 自带校验命令），Docker 镜像补充 `b3sum` 或明确替代方案。
- 测试：所有 `sha256` 期望值改 BLAKE3 checksum；增加官方测试向量和 amd64/arm64/纯 Go 回退验证。

`t_file.checksum` 在 stream 模式下仍可为空；legacy 模式计算源文件 BLAKE3 checksum。PAD 仍不计算 checksum。

## 风险与取舍

- BLAKE3 不是 FIPS/NIST 标准；接受该限制。若未来需要 FIPS，再增加 SHA-256 路径，不在本阶段预留双路径。
- BLAKE3 压缩函数为 7 轮（BLAKE2s 为 10 轮），安全边际较薄；目前没有已知实用攻击。用于防意外损坏足够，不用于对抗性篡改。
- 外部工具 `b3sum` 普及度低于 `sha256sum`；下游需按新 manifest 重建校验流程。
- 性能收益主要在 `stripe validate`、`fsck --checksum` 和 pack 的哈希段；EC 编码/重建、压缩和 I/O 会稀释收益。目标机型需复测。

## 验证命令

```sh
go test ./internal/checksum
# 纯 Go 回退路径（386 不使用 amd64/arm64 汇编）；本机不能运行时用 -c 交叉编译
GOOS=linux GOARCH=386 go test -c ./internal/checksum -o /tmp/packfs-checksum-386.test
GOOS=linux GOARCH=arm64 go test -c ./internal/checksum -o /tmp/packfs-checksum-arm64.test
```

amd64 本机执行；arm64/386 在目标环境执行同一测试二进制。

## 验证记录

- 2026-12-12 dcu（Linux amd64，Go 1.27.4）：设置 `PACKFS_TEST_PG_URL` 后 `go test -count=1 ./...` 全部通过；PostgreSQL 临时 schema 覆盖 `t_shard.checksum` 的 insert/update/scan。
- 2026-12-12 dcu：Debian 13 容器内 `b3sum 1.8.1` 对 3 MiB pack shard 的结果与 `packfs shard path --json` 的 `checksum` 一致。

## 验收

- 全仓库不再有 `sha256` 字段名、JSON key、TSV 表头、manifest 字段和错误信息（历史兼容说明除外，逐步清理）。
- `pack`、`unpack`、`verify`、`validate`、`recover`、`fsck` 全部使用 BLAKE3 checksum，且与 `b3sum` 对同一文件结果一致。
- `arcset.json` 为 v3，包含 `checksum` 和 `checksum_algo: "blake3"`。
- 并发压测确认没有因为 BLAKE3 自动并行导致 CPU 过载。
