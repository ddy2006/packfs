# CLAUDE.md

This file provides guidance to Claude Code when working in `cmd/cli/`.

> **2026-12 设计**：CLI 按数据面/元数据面拆分，`--dataset-db` 缺省 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时 `dataset create` 使用固定目录。命令见 `docs/design/commands-db.md`；数据面为 `stripe pad/ec/validate/recover`，控制面为 `arcset import-data-shard/import-parity/import-recovered`。`examples/astro` 已迁移；WebUI 已切换到新 API；旧 API 已删除。

## 架构

三层分离，`main.go` 不包含业务逻辑：

```
cmd/cli/
├── main.go            # 入口：import 子包，组装命令树
├── root.go            # package main：rootCmd、日志初始化、execRoot
├── <domain>/<domain>.go  # package <domain>：导出 Command() *cobra.Command
```

```
cmd/cli/<domain>/   →  CLI 适配层：参数解析、调用 internal、格式化输出
internal/<domain>/  →  领域模型 + Store + 业务逻辑
```

## 添加新命令

1. 在 `cmd/cli/<domain>/` 下创建子包
2. 导出 `Command() *cobra.Command`，内部通过工厂函数创建子命令并注册 flag
3. 在 `cmd/cli/main.go` 中 import 并 `rootCmd.AddCommand(<domain>.Command())`

```go
func Command() *cobra.Command {
    cmd := &cobra.Command{Use: "xxx", Short: "..."}
    cmd.AddCommand(subCmd1(), subCmd2())
    return cmd
}

func subCmd1() *cobra.Command {
    cmd := &cobra.Command{Use: "do", RunE: func(...) { ... }}
    cmd.Flags().String("flag-name", "", "description")
    return cmd
}
```

## 参数命名

- 目录路径：`--source-root` / `--target-root`
- 单文件/定位：`--shard-file`、`--dataset-seq`、`--stripe-seq`、`--partition`、`--pos`
- 标识：`--name`、`--id`、`--dataset-db`、`--arcset-id`、`--dataset-uid`

## 分组计划

不再使用旧 shard 分组 `.def`；`examples/astro/dataset-1.def`、`dataset-2.def` 仅为仿真/脚本配置。`dataset create` 扫描源目录，写 `t_file` + `t_shard(state=planned)` + `t_segment`；`shard pack --dataset-seq=N` 读计划生成单个 shard。默认按 `--group-*` 生成序号计划；应用自定义分组/命名通过 `--plan-file` 导入外部 plan，平台不解析时间/channel/扩展名。

## 命令参考

```sh
# 数据面，不写库
packfs shard pack --dataset-db=./dataset.db --dataset-seq=N --metadata-out=... [--io-mode=stream|legacy]
packfs shard preload --dataset-db=./dataset.db --dataset-seq=N [--source-path=...] --metadata-out=...
packfs shard unpack --dataset-db=./dataset.db --target-root=... [--io-mode=stream|legacy]
packfs shard copy --dataset-db=... | --arcset-id=... [--io-mode=stream|legacy]
packfs shard verify --dataset-db=... | --arcset-id=... [--group=G] [--stripe-seq=S] [--pos=P]
packfs shard path --dataset-db=... | --arcset-id=...
packfs stripe list --arcset-id=... [--group=G] [--state=...] [--json]
packfs stripe show --arcset-id=... [--group=0] --stripe-seq=N [--json]
packfs stripe pad --arcset-id=... [--group=0] --stripe-seq=N --metadata-out=...
packfs stripe ec --arcset-id=... [--group=0] --stripe-seq=N [--io-mode=stream|legacy] --metadata-out=...
packfs stripe validate --arcset-id=... [--group=0] --stripe-seq=N
packfs stripe recover --arcset-id=... [--group=0] --stripe-seq=N [--io-mode=stream|legacy]

# dataset 元数据面
packfs dataset create --root-dir=... --shard-max-bytes=... [--dataset-db=./dataset.db] [--plan-file=plan.tsv]
packfs dataset import-shard --dataset-db=... --metadata-dir=...
packfs dataset add-replica / remove-replica --dataset-db=...
packfs dataset mark-built --dataset-db=...
packfs dataset register --dataset-db=...                    # 补登记 PG dataset/shard 摘要
packfs dataset sync --dataset-dir=...                       # 批量补登记
packfs dataset touch-access --dataset-db=... | --dataset-uid=...
packfs dataset read-file --dataset-db=... --file-path=... [--output=...]  # 流式读取单文件（复用 FUSE 索引）
packfs dataset list-shards --dataset-db=... [--state=planned|packed]
packfs dataset list [--dataset-dir=...]

# arcset 控制面
packfs arcset create --name=... --target-root=... --ec=... \
  --partition-capacity=... --shard-max-bytes=...
packfs arcset append --id=... [--dataset-db=./dataset.db]
packfs arcset import-data-shard --id=... --dataset-uid=... --dataset-seq=N  # 支持乱序
packfs arcset import-recovered --id=... --metadata-dir=...
packfs arcset import-parity --id=... --metadata-dir=...
packfs arcset add-replica / remove-replica --id=...
packfs arcset release-disk --id=... [--partition=P] [--kind=global|node] [--dry-run]  # 释放已上带校验后的磁盘副本
packfs arcset complete --id=...
packfs arcset expand --id=... --add-groups=N
packfs arcset export --id=...
packfs arcset show --id=...

# 挂载
packfs fs mount --source-root=... | --dataset-db=... | --arcset-id=...
packfs fs mount --arcset-id=... --dataset-db-dir=...
packfs fs list [--json]
packfs fs umount --mount-point=...
packfs fs fsck --dataset-db=... | --arcset-id=... [--dataset-db-dir=...] [--checksum] [--ec] [--json]

# 数据库维护
packfs db migrate
```

`--dataset-db` 缺省为当前目录的 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时 `dataset create` 使用固定目录。数据面命令不写 SQLite/PG；元数据面命令不搬运 shard 文件。旧 `shard make/validate`、`dataset unpack`、`arcset build-data/make-ec/recover` 不保留。WebUI 已拆为独立 `packfs-webui`，不在 CLI 命令树内。

`--io-mode=stream|legacy` 选择数据面实现：默认 `stream`；`legacy` 复现旧路径用于性能对比。也可用 `PACKFS_SHARDIO_MODE`。`pack` 仅 bin 生效，tar/iso 不受影响；`unpack` 的 stream 仅覆盖 bin，tar/iso 仍走旧实现；`dataset create` / `mark-built` 的 legacy 模式保留源文件 checksum / 全量重读。
