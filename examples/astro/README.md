# SKA 天文数据打包示例

> 2026-12 目标设计：本文脚本仍按旧 CLI（`shard make`、`dataset unpack`、`arcset make-ec` 等）描述；待按数据面/元数据面命令改造，目标见 `docs/design/commands-db.md`。

## 数据特征

- dataset: 1177938016
- 文件名格式: `1177938016/<start_ts>_<end_ts>_ch<channel>.dat`
- channel: 133 ~ 156（24 个）
- 时间跨度可配置，当前 `dataset.def` 为 80 秒
- 文件总数与总容量由 `dataset.def` 决定

## 运行

### 1. PostgreSQL（arcset / EC 前置）

arcset 元数据保存在全局 PostgreSQL。首次运行前，在仓库根目录构建并启动独立实例：

```sh
docker build -t packfs/database build/postgres
docker run -d --name packfs-pg \
  -e POSTGRES_DB=packfs \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_PASSWORD=changeme \
  -p 5432:5432 \
  -v packfs-pgdata:/var/lib/postgresql \
  packfs/database

export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable'
docker exec packfs-pg pg_isready -U packfs -d packfs
docker exec packfs-pg psql -U packfs -d packfs -c '\dt'
```

镜像首次启动时会自动执行 `build/postgres/arcset_schema.sql`；初始化脚本只在空数据卷上运行。需要重置数据库时：

```sh
docker rm -f packfs-pg
docker volume rm packfs-pgdata
```

仅做 dataset 打包（`pack-serial.sh`）不需要 PostgreSQL。

### 2. 打包流程

在 `examples/astro/` 下执行。`full-pipeline.sh` 会先清理并重建 `./data`，已包含模拟数据、dataset 和 arcset 全流程，不需要先跑 `pack-serial.sh`。

```sh
# 仅 dataset：模拟数据 + 串行打包 + 解包校验
bash simulate.sh
bash pack-serial.sh

# 完整流程（含 arcset / EC / recover）
export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable'
bash full-pipeline.sh --with-ec

# 清理本地数据（不清理 PostgreSQL 数据卷）
bash full-pipeline.sh --clean
```

### 3. FUSE 挂载（可选）

需要系统安装可用的 FUSE（Linux FUSE3 或 macFUSE）。挂载不写数据库，`fs list` / `fs umount` 读取本机 OS 挂载表。

```sh
# dataset 未加入 arcset 时
packfs fs mount --source-root=./data/db --mount-point=/tmp/packfs-mnt

# full-pipeline 已执行时，dataset 已被吸收，使用 arcset 挂载
PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable' \
  packfs fs mount --arcset-id=<id> --dataset-db-dir=./data/db --mount-point=/tmp/packfs-mnt

packfs fs list
packfs fs fsck --dataset-db=./data/db/<uid>.db
packfs fs fsck --arcset-id=<id> --checksum --ec
packfs fs umount --mount-point=/tmp/packfs-mnt
```

> 本机 macOS 14 + osxfuse（2019）环境在 go-fuse `getConnection` 阻塞，实际 mount 需在兼容环境验收；索引与读取已有单元测试。

环境变量：

| 变量 | 默认 | 说明 |
|------|------|------|
| `PACKFS_BIN` | `packfs` | packfs 二进制路径 |
| `DATA_ROOT` | `./data` | 数据根目录 |
| `PACKFS_PG_URL` | — | PostgreSQL DSN；arcset/EC 流程必需 |
| `PACKFS_DATASET_DB_DIR` | — | `dataset create` 的默认 SQLite 目录 |
| `SHARD_MAX_BYTES` | `10MiB` | dataset shard 上限 |
| `PARTITION_CAPACITY` | `10GB` | arcset 单分区容量 |

`full-pipeline.sh` 会实际执行：

```text
simulate
→ dataset create
→ gen-def
→ shard make
→ dataset mark-built
→ dataset unpack（移动前校验）
→ arcset create / append / build-data
→ arcset make-ec
→ arcset validate
→ arcset export
→ 删除一个 DATA shard → arcset recover → validate
```

## 文件说明

| 文件 | 用途 |
|------|------|
| `dataset.def` | 数据集配置（时间、channel、分组参数） |
| `simulate.sh` | 生成固定大小随机数据文件 |
| `gen-def.sh` | 按 channel 分组，40 文件/shard，写 `# dataset_db` |
| `pack-serial.sh` | dataset 串行打包 + 解包校验 |
| `full-pipeline.sh` | dataset + arcset + EC + recover 全流程 |
| `unpack.sh` | 解包辅助 |
| `scalebox/` | 分布式打包示例（命令需同步新 CLI） |

## 验收标准

- `dataset mark-built` 校验全部 DATA shard SHA-256 通过
- 解包文件数与原始文件数一致
- `arcset validate --stage=all` 通过
- 删除一个 DATA shard 后 `arcset recover` 恢复；SHA-256 与 `arcset.json` 一致
- `arcset.json` 可重复导出
