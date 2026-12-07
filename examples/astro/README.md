# SKA 天文数据打包示例

> 2026-12 设计：脚本已切到数据面/元数据面命令；`shard make`、`dataset unpack`、`arcset build-data/make-ec/recover` 不再使用。完整命令见 `docs/design/commands-db.md`。

## 数据特征

- dataset: `1177938016`
- 文件名格式：`1177938016/<start_ts>_<end_ts>_ch<channel>.dat`
- channel：133 ~ 156（24 个）
- `dataset.def` 是仿真/脚本配置（不是旧 shard `.def`），控制仿真参数、打包格式/压缩、每个 shard 的最大文件数（`group_size`，默认 40）；最终分组仍写入 `t_shard`/`t_segment`
- dataset 按 channel 分组：`--group-regex='ch([0-9]+)' --group-index=1 --group-size=40`

## 运行

手工逐条调用 CLI 的步骤见 [MANUAL.md](MANUAL.md)；脚本流程见下文。

### 1. PostgreSQL（arcset / EC 前置）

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
```

仅做 dataset 打包（`pack-serial.sh`）不需要 PostgreSQL。

### 2. 打包与解包

在 `examples/astro/` 下执行。`full-pipeline.sh` 会先清理并重建 `./data`。

```sh
# 仅 dataset：模拟数据 + 计划 + shard pack/import + mark-built + 解包校验
bash simulate.sh
bash pack-serial.sh

# 完整流程（含 arcset / EC / recover）
export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable'
bash full-pipeline.sh --with-ec

# 清理本地数据（不清理 PostgreSQL 数据卷）
bash full-pipeline.sh --clean
```

### 3. WebUI 全流程（可选）

不通过 CLI 脚本，直接在 WebUI 的 **New Pipeline** 中跑完 dataset + arcset + EC + export。
详细字段、预期结果和排错见 [WEBUI.md](WEBUI.md)。

```sh
go build -o /tmp/packfs ./cmd/cli
go build -o /tmp/packfs-webui ./cmd/webui

ROOT=/tmp/packfs-webui-astro
rm -rf "$ROOT"
mkdir -p "$ROOT"/{db,jobs,shard,arcset,data}
DATA_ROOT="$ROOT/data" bash simulate.sh dataset.def

PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable' \
  /tmp/packfs-webui --addr=127.0.0.1:8080 \
  --db-dir="$ROOT/db" --job-dir="$ROOT/jobs" --packfs-bin=/tmp/packfs
```

浏览器打开 `http://127.0.0.1:8080`，在 Datasets 页点击 **New Pipeline**。

> WebUI `full_pipeline` 当前不包含 recover、unpack 和 FUSE 挂载；这些仍按 [MANUAL.md](MANUAL.md) 使用 CLI。

### 4. Docker 镜像（保留现有脚本调用）

镜像以 `packfs/cli:latest` 为基础，容器内仍执行原来的 `bash full-pipeline.sh`，不增加新的 CLI 参数层。

```sh
cd examples/astro
make build          # 先构建 build/cli，再构建 packfs/astro:latest
```

仅 dataset 流程：

```sh
make run
# 等价于：
# docker run --rm -v "$PWD:/work" \
#   -e DATA_ROOT=/work/data packfs/astro:latest bash full-pipeline.sh
```

完整 arcset/EC/recover 流程：

```sh
export PACKFS_PG_URL='postgres://packfs:changeme@host.docker.internal:5432/packfs?sslmode=disable'
make run-ec
```

也可以直接调用原脚本：

```sh
docker run --rm --add-host=host.docker.internal:host-gateway \
  -v "$PWD:/work" \
  -e DATA_ROOT=/work/data \
  -e PACKFS_PG_URL="$PACKFS_PG_URL" \
  packfs/astro:latest bash full-pipeline.sh --with-ec
```

`full-pipeline.sh` 会清理并重建 `DATA_ROOT`；挂载目录下的 `data/` 必须是可丢弃目录。

Docker 测试脚本 `docker-test.sh` 通过环境变量控制：

| 变量 | 默认 | 说明 |
|------|------|------|
| `PACKFS_TEST_IMAGE` | `packfs/astro:latest` | 被测镜像 |
| `PACKFS_TEST_WORK` | 临时目录 | 挂载到容器 `/work`，实际数据在 `$PACKFS_TEST_WORK/data`；显式指定时保留 |
| `PACKFS_TEST_PG_URL` | — | 设置时追加 `--with-ec`，跑完整流程 |
| `PACKFS_TEST_EC` | `4+2` | 传给 `full-pipeline.sh --ec` |
| `PACKFS_TEST_SHARD_MAX_BYTES` | — | 映射为 `SHARD_MAX_BYTES` |
| `PACKFS_TEST_PARTITION_CAPACITY` | — | 映射为 `PARTITION_CAPACITY` |
| `PACKFS_TEST_KEEP_WORK` | `0` | 设为 `1` 保留默认临时工作目录 |
| `PACKFS_TEST_SKIP_BUILD` | `0` | 设为 `1` 跳过镜像构建 |

```sh
# dataset-only
./docker-test.sh

# 完整流程；PG 地址必须是容器可访问的地址
PACKFS_TEST_PG_URL='postgres://packfs:changeme@host.docker.internal:5432/packfs?sslmode=disable' \
  ./docker-test.sh

# 或由 make 先构建镜像再测试
make test
```

### 5. FUSE 挂载（可选）

```sh
# dataset：从含 *.db 的目录自动发现
packfs fs mount --source-root=./data/db --mount-point=/tmp/packfs-mnt

# arcset：PG 必需
PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable' \
  packfs fs mount --arcset-id=<id> --dataset-db-dir=./data/db --mount-point=/tmp/packfs-mnt

packfs fs list
packfs fs fsck --dataset-db=./data/db/dataset.db
packfs fs fsck --arcset-id=<id> --checksum --ec
packfs fs umount --mount-point=/tmp/packfs-mnt
```

## 环境变量

| 变量 | 默认 | 说明 |
|------|------|------|
| `PACKFS_BIN` | `packfs` | packfs 二进制路径 |
| `DATA_ROOT` | `./data` | 数据根目录 |
| `PACKFS_PG_URL` | — | PostgreSQL DSN；arcset/EC 流程必需 |
| `SHARD_MAX_BYTES` | `10MiB` | dataset shard 上限 |
| `PARTITION_CAPACITY` | `10GB` | arcset 单分区容量 |
| `SKIP_SIMULATE` | — | 非空则跳过仿真数据生成 |

## 文件说明

| 文件 | 用途 |
|------|------|
| `dataset.def` | 仿真/脚本配置（name/时间/channel/file_bytes/format/compress/group_size），不是旧 shard `.def` |
| `simulate.sh` | 生成固定大小随机数据文件 |
| `pack-serial.sh` | dataset 计划、shard pack/import、mark-built、解包校验 |
| `full-pipeline.sh` | dataset + arcset + EC + recover 全流程 |
| `MANUAL.md` | 纯手工 CLI 操作步骤（推荐按此验收） |
| `WEBUI.md` | 通过 WebUI `full_pipeline` 跑通 dataset + arcset + EC + export |
| `unpack.sh` | 解包辅助（转发 `shard unpack`） |
| `Dockerfile` / `.dockerignore` | 基于 `packfs/cli` 的 astro 示例镜像 |
| `Makefile` | `build` / `run` / `run-ec` / `test` / `shell` / `clean` |
| `docker-test.sh` | 环境变量控制的 Docker 测试入口 |

旧 `scalebox/`、`ec_app/`、`gen-def.sh`、`pack-scalebox.sh` 已删除；外部流水线调用 `shard pack/copy` 与 `stripe pad/ec/recover`。

`full-pipeline.sh` 实际执行：

```text
simulate
→ dataset create（计划）
→ shard pack + dataset import-shard
→ dataset mark-built
→ shard unpack（校验）
→ arcset create / append / import-data
→ stripe pad + arcset import-parity
→ stripe ec + arcset import-parity
→ 按 stripe 执行 stripe validate
→ arcset complete → arcset export
→ 删除一个 DATA 副本 → stripe recover → arcset import-recovered
→ stripe ec + arcset import-parity（恢复后重建 EC）→ 按 stripe validate → arcset complete → arcset export
```

> 示例脚本使用 `stripe list/show/pad/ec/validate/recover`、`arcset import-parity/import-recovered`。

## 验收标准

- `dataset mark-built` 校验全部 DATA shard SHA-256 通过
- 解包文件数与原始文件数一致
- 每个 stripe 的 `stripe validate` 通过
- 删除一个 DATA 副本后 `stripe recover` 重建；SHA-256 与 `shard path` 记录一致
- 恢复后 `stripe ec` + `arcset import-parity` 重建 EC，`stripe list` 所有 stripe 为 `ec_ready`
- `arcset complete` 通过，随后 `arcset export` 可重复执行
