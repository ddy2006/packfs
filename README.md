# packfs

将小文件打包成大文件（shard），减少磁盘碎片，提高性能。

```
dataset SQLite ──dataset_uid──> PG t_dataset_ref ──r_arcset_dataset_ref──> arcset
       └── DATA shard ──> segment ──> file                              └── stripe ──> shard
```

## 快速开始

```sh
# 1) 创建 dataset 计划；默认使用当前目录 ./dataset.db，设置 PACKFS_STORE_ROOT 时使用固定目录
packfs dataset create --root-dir=/data/source --shard-max-bytes=1073741824

# 2) 查看计划；异步打包单个 shard，并写回 dataset 元数据
packfs dataset list-shards --state=planned
packfs shard pack --dataset-seq=0 --metadata-out=/data/meta/0
packfs dataset import-shard --metadata-dir=/data/meta/0
# 重复其他 seq；全部 packed 后：
packfs dataset mark-built

# 3) 创建 arcset（PG）
packfs arcset create --name=my-arc --target-root=/data/arc \
  --ec=8+4 --partition-capacity=18TB --shard-max-bytes=1073741824

# 4) 注册 dataset；只登记计划，不构建、不冻结
packfs arcset append --id=1

# 5) 逐个导入 DATA placement（每个 packed shard 一次；只写元数据，不移动文件）
packfs arcset import-data-shard --id=1 --dataset-uid=<uid> --dataset-seq=<seq>

# 6) 生成 PAD/EC（数据面），导入 EC 元数据
packfs stripe pad --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/data/pad
packfs arcset import-parity --id=1 --metadata-dir=/data/pad
packfs stripe ec --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/data/ec
packfs arcset import-parity --id=1 --metadata-dir=/data/ec

# 7) 查看条带、按 stripe 校验 DATA；失败时按 stripe 恢复
packfs stripe list --arcset-id=1 --json
packfs stripe show --arcset-id=1 --group=0 --stripe-seq=0
packfs stripe validate --arcset-id=1 --group=0 --stripe-seq=0
packfs stripe recover --arcset-id=1 --group=0 --stripe-seq=0 --metadata-out=/data/recover
packfs arcset import-recovered --id=1 --metadata-dir=/data/recover

# 8) 布局完整性检查后导出
packfs arcset complete --id=1
packfs arcset export --id=1
```

> 以上命令已按 `docs/design/objects.md` 的四类对象模型实现。需要应用自定义 shard 名称/分组时，由应用脚本生成 `plan.tsv`，再执行 `packfs dataset create ... --plan-file=plan.tsv`；契约见 `docs/design/app-shard-naming.md`。

`arcset complete` 只检查 PG 布局完整性并置 `status=completed`，不读取 shard 文件，也不代表全量 checksum/EC 校验通过。`arcset export` 要求 `status=completed`，manifest 会带出 `health` 和 `parity_degraded`。

环境变量：

- `PACKFS_PG_URL`：arcset 全局 PostgreSQL DSN。
- 已有 PG 数据库升级 schema：`packfs db migrate`。
- dataset SQLite 缺省为当前目录 `./dataset.db`；`PACKFS_STORE_ROOT` 下 `dataset create` 使用固定目录；`--dataset-db` 覆盖。
- `PACKFS_TEST_PG_URL`：仅测试用；PG 集成测试在临时 schema 中运行，未设置时跳过。

完整应用验收提供三种独立方式：CLI 见 `examples/astro/MANUAL.md`，Docker 镜像见 `examples/astro/DOCKER.md`，WebUI 见 `examples/astro/WEBUI.md`。三种方式共用 `examples/astro/data/raw` 下的预生成数据，产物分别写到同级的 `cli/`、`docker/`、`webui/`。WebUI 通过独立命令 `packfs-webui --db-dir=...` 启动，arcset 功能需要 `PACKFS_PG_URL`；数据面命令仍由 CLI/worker 执行。

## 打包格式

支持 **bin**（二进制拼接）、**tar** 和 **iso**，以及 **zstd** / **xz** 压缩（shard 级或 segment 级）。`bin` 支持大文件跨 shard；`tar` / `iso` 不拆分文件。`zstd_seekable` 未实现，创建或打包时直接报错。

## 文档

| 文档 | 内容 |
|------|------|
| `docs/README.md` | 文档总入口、分层与维护约定 |
| `docs/design/README.md` | 系统架构与设计索引、实现状态、已确认方向 |
| `docs/design/overview.md` | 系统概览、领域模型、核心流程 |
| `docs/data-plane/README.md` | 数据面 I/O、性能、执行模型与基准 |
| `docs/data-plane/workloads.md` | preload/gen/validate/recover 的字节、流数、缓存与 CPU 模型 |
| `docs/data-plane/execution.md` | 执行流水线、I/O 与计算重叠、并发与背压 |
| `docs/data-plane/profiles.md` | HDD RAID、HDD JBOD、NVMe 的 profile 与操作选择 |
| `docs/design/storage-architecture.md` | dataset SQLite + PostgreSQL |
| `docs/design/shard-location.md` | 目录、副本、定位与增量构建（目标模型） |
| `docs/design/commands-db.md` | 命令、DB 字段与实现顺序 |
| `docs/design/app-shard-naming.md` | 平台默认计划与外部 plan.tsv 契约 |
| `docs/design/ec-streaming.md` | 大 shard 流式 EC |
| `examples/astro/MANUAL.md` | CLI 手工全流程 |
| `examples/astro/DOCKER.md` | Docker 镜像全流程 |
| `examples/astro/WEBUI.md` | WebUI 全流程 |
| `examples/astro/README.md` | 示例入口、统一数据准备与脚本说明 |
| `build/README.md` | PostgreSQL 容器与 schema |

## 技术栈

Go + SQLite + PostgreSQL + Cobra + Reed-Solomon。详见 `CLAUDE.md`。
