# SKA 天文数据打包示例

`examples/astro` 用 1920 个仿真文件验证 packfs 的 dataset 打包、arcset、EC、恢复和导出。三种运行方式：

| 方式 | 文档 | 适用 |
|---|---|---|
| CLI 逐条命令 | [MANUAL.md](MANUAL.md) | 观察每一步的输入、输出和数据库状态 |
| Docker 镜像 | [DOCKER.md](DOCKER.md) | 宿主机只装 Docker，不装 Go |
| WebUI | [WEBUI.md](WEBUI.md) | `full_pipeline` 可选 `plan_file`，填写预生成 plan 的绝对路径 |

## 统一数据准备

三种方式共用同一份原始数据，放在仓库内可见目录：

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"

DATA_ROOT="$RAW" bash "$REPO/examples/astro/simulate.sh" \
  "$REPO/examples/astro/dataset.def"

find "$RAW/dat/1177938016" -type f | wc -l
# 1920
```

数据就绪后，按 MANUAL/DOCKER/WEBUI 执行；MANUAL/WebUI 使用下一节的共享 plan，Docker 镜像内自行生成 plan。三份操作文档不再重复数据准备。

每个文件只覆盖 1 秒，文件名格式：

```text
1177938016/1177938016_1177940019_ch133.dat
```

目录布局：

```text
examples/astro/data/raw/dat/1177938016/   # 原始数据，三种方式共用
examples/astro/data/plan.tsv              # 共享应用 plan，MANUAL/WebUI 使用
examples/astro/data/cli/                  # MANUAL.md 输出
examples/astro/data/docker/               # DOCKER.md 输出
examples/astro/data/webui/                # WEBUI.md 输出
examples/astro/data/bin/                  # CLI/WebUI 二进制
```

`examples/astro/data/` 被 `.gitignore` 和 `.dockerignore` 忽略，不会提交，也不打进镜像。

## 自定义 shard 计划

平台默认 shard 名是 `<seq>.<format>`。astro 使用应用 planner 生成自己的 plan：

```text
gen-plan.py 生成 plan.tsv
→ dataset create --plan-file=plan.tsv
→ shard pack
```

生成共享 plan：

```sh
export PLAN_TSV="$ASTRO_DATA/plan.tsv"

python3 "$REPO/examples/astro/gen-plan.py" \
  --def "$REPO/examples/astro/dataset.def" \
  --root-dir "$RAW/dat" \
  --output "$PLAN_TSV"

head -3 "$PLAN_TSV"
```

预期前几行：

```text
# packfs-plan v1
shard_name	file_path	offset	size
1177940019_1177940058_ch133.tar.zst	1177938016/1177938016_1177940019_ch133.dat	0	0
```

CLI 和 WebUI 直接使用 `$PLAN_TSV`；Docker 镜像内的 `full-pipeline.sh` 从同一份 `$RAW/dat` 自行生成 plan。

astro 的 shard 名规则：

```text
<start_ts>_<end_ts>_ch<channel>.tar.zst
```

- `start_ts` 是 shard 内首个文件的时间戳，`end_ts` 是最后一个文件的时间戳，右闭区间。
- 按 channel 分组，每 40 个文件一个 shard。
- `tar+zstd` 用 `.tar.zst`，`bin+zstd` 用 `.bin.zst`。

平台不解析时间、channel 或扩展名；这些规则只在 `gen-plan.py` 中。

## 预期结果

| 项目 | 数量 |
|---|---:|
| 原始文件 | 1920 |
| DATA shard | 48 |
| stripe | 12 |
| EC shard | 24 |
| 总 shard | 72 |

示例 shard 名：

```text
1177940019_1177940058_ch133.tar.zst
```

## 脚本

| 文件 | 用途 |
|---|---|
| `simulate.sh` | 按 `dataset.def` 重建数据集目录，生成每秒一个文件 |
| `gen-plan.py` | 应用 planner：按 channel/40 生成自定义 `plan.tsv` |
| `pack-serial.sh` | planner、dataset create、pack/import、mark-built、unpack |
| `full-pipeline.sh` | dataset + plan + arcset + EC + recover + export 全流程 |
| `Dockerfile` / `.dockerignore` | 基于 `packfs/cli` 的 astro 示例镜像 |
| `Makefile` | `build` / `run` / `run-ec` / `test` / `shell` / `clean` |
| `docker-test.sh` | 环境变量控制的 Docker 测试入口 |

`full-pipeline.sh` 执行顺序：

```text
simulate（可跳过）
→ gen-plan.py
→ dataset create --plan-file
→ shard pack + dataset import-shard
→ dataset mark-built
→ shard unpack
→ arcset create / append / import-data-shard（逐 shard）
→ stripe pad + arcset import-parity
→ stripe ec + arcset import-parity
→ stripe validate
→ arcset complete → arcset export
→ 删除一个 DATA 副本 → stripe recover → arcset import-recovered
→ stripe ec + arcset import-parity → stripe validate
→ arcset complete → arcset export
```

`SOURCE_ROOT` / `DATA_ROOT` 仍支持原始数据和输出分离；默认 `SOURCE_ROOT=DATA_ROOT`。

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `PACKFS_BIN` | `packfs` | packfs 二进制路径 |
| `DATA_ROOT` | `./data` | 输出根目录；会被清理 |
| `SOURCE_ROOT` | `DATA_ROOT` | 原始数据根目录；与输出分离时配合 `SKIP_SIMULATE` |
| `PACKFS_PG_URL` | — | PostgreSQL DSN；arcset/EC 流程必需 |
| `SHARD_MAX_BYTES` | `10MiB` | dataset shard 上限 |
| `PARTITION_CAPACITY` | `10GB` | arcset 单分区容量 |
| `SKIP_SIMULATE` | — | 非空则跳过数据生成；`SOURCE_ROOT` 必须与 `DATA_ROOT` 不同 |

## 验收标准

- `dataset create --plan-file` 后 48 个 planned shard，名称为 `<start>_<end>_ch...`
- `dataset mark-built` 校验全部 DATA shard SHA-256 通过
- `shard unpack` 文件数与原始文件数一致（1920）
- 每个 stripe 的 `stripe validate` 通过
- 删除一个 DATA 副本后 `stripe recover` 重建，SHA-256 与 `shard path` 记录一致
- 恢复后 `stripe ec` + `arcset import-parity` 重建 EC，所有 stripe 回到 `ec_ready`
- `arcset complete` 通过，`arcset export` 生成 `arcset.json`
