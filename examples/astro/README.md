# SKA 天文数据打包示例

`examples/astro` 用两个 SKA 仿真 dataset 验证 packfs 的 dataset 打包、arcset 追加、`5+2` EC 和 PAD 生成。三种运行方式：

| 方式 | 文档 | 适用 |
|---|---|---|
| CLI 逐条命令 | [MANUAL.md](MANUAL.md) | 观察每一步的输入、输出和数据库状态 |
| Docker 细粒度脚本 | [DOCKER.md](DOCKER.md) | 容器内用 `build/cli/scripts` 逐条执行；数据准备见本文 |
| WebUI | [WEBUI.md](WEBUI.md) | `full_pipeline` + `dataset_pipeline` + Arcset append |

三份操作文档共用同一份数据准备，但 Docker 和 WebUI 的 job/脚本边界不同，步骤不要求逐条对应。

## 统一数据准备

三种方式共用同一份原始数据，放在仓库内可见目录：

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"

for def in dataset-1.def dataset-2.def; do
  DATA_ROOT="$RAW" bash "$REPO/examples/astro/simulate.sh" \
    "$REPO/examples/astro/$def"
done

find "$RAW/dat" -type f | wc -l
# 3840
```

两个 dataset 各 1920 个文件：

| dataset | 时间戳范围 | channel | 文件数 | DATA shard |
|---|---|---|---:|---:|
| `1177938016` | `1177940019..1177940098` | 133–156 | 1920 | 48 |
| `1371581520` | `1371581520..1371581599` | 133–156 | 1920 | 48 |

每个文件只覆盖 1 秒，文件名格式：

```text
1177938016/1177938016_1177940019_ch133.dat
1371581520/1371581520_1371581520_ch133.dat
```

## 自定义 shard 计划

平台默认 shard 名是 `<seq>.<format>`。astro 使用应用 planner 为每个 dataset 生成自己的 plan：

```sh
export PLAN1="$ASTRO_DATA/plan-1177938016.tsv"
export PLAN2="$ASTRO_DATA/plan-1371581520.tsv"

python3 "$REPO/examples/astro/gen-plan.py" \
  --def "$REPO/examples/astro/dataset-1.def" \
  --root-dir "$RAW/dat/1177938016" \
  --output "$PLAN1"

python3 "$REPO/examples/astro/gen-plan.py" \
  --def "$REPO/examples/astro/dataset-2.def" \
  --root-dir "$RAW/dat/1371581520" \
  --output "$PLAN2"
```

每个 plan 输出：

```text
files: 1920 shards: 48
```

`gen-plan.py` 和 `dataset create` 的 `--root-dir` 都指向单个 dataset 目录（如 `$RAW/dat/1177938016`），不能指向包含两个 dataset 的父目录；plan 的 `file_path` 相对该目录。

预期的 shard 名：

```text
1177940019_1177940058_ch133.tar.zst
1371581520_1371581559_ch133.tar.zst
```

plan 的 `file_path` 相对于各自 dataset 目录，例如：

```text
1177940019_1177940058_ch133.tar.zst	1177938016_1177940019_ch133.dat	0	0
```

astro 的 shard 名规则：

```text
<start_ts>_<end_ts>_ch<channel>.tar.zst
```

- `start_ts` 是 shard 内首个文件的时间戳，`end_ts` 是最后一个文件的时间戳，右闭区间。
- 按 channel 分组，每 40 个文件一个 shard。
- `tar+zstd` 用 `.tar.zst`，`bin+zstd` 用 `.bin.zst`。

平台不解析时间、channel 或扩展名；这些规则只在 `gen-plan.py` 中。

## 目录布局

```text
examples/astro/data/raw/dat/1177938016/   # dataset 1 原始数据
examples/astro/data/raw/dat/1371581520/   # dataset 2 原始数据
examples/astro/data/plan-1177938016.tsv   # dataset 1 的 plan
examples/astro/data/plan-1371581520.tsv   # dataset 2 的 plan
examples/astro/data/cli/                  # MANUAL.md 输出
examples/astro/data/docker/               # DOCKER.md 输出
examples/astro/data/webui/                # WEBUI.md 输出
examples/astro/data/bin/                  # CLI/WebUI 二进制
```

`examples/astro/data/` 被 `.gitignore` 和 `.dockerignore` 忽略，不会提交，也不打进镜像。

## 预期结果

| 项目 | 数量 |
|---|---:|
| 原始文件 | 3840 |
| DATA shard | 96 |
| stripe | 20 |
| EC shard | 40 |
| PAD shard | 4 |
| 物理 shard 总数 | 140 |

`5+2` 的 DATA 逻辑槽位每 stripe 5 个：

- dataset1 的 48 个 shard 占 `global_order=0..47`；dataset2 从 48 开始。
- 两个 dataset 合计 96 个 shard，`96 = 19×5 + 1`。
- 最后一个 stripe（`stripe_seq=19`）只有 1 个 DATA，其余 4 个位置用 PAD 补齐。
- 每个 stripe 生成 2 个 EC，共 `20×2=40` 个。

操作顺序是先完成 dataset1，再追加 dataset2：

1. dataset1 的 48 个 shard 形成 10 个 stripe，边界 stripe（`stripe_seq=9`）有 3 个 DATA、2 个 PAD。生成 PAD/EC 并 `arcset complete` 后，状态为 `completed`，计数为 `DATA=48 EC=20 PAD=2`。
2. 追加 dataset2 后，它的前两个 shard 正好填入 `stripe_seq=9` 的空位，原来的 2 个 PAD 被替换，该 stripe 的 EC 被删除并标记 `stale`。中间态为 `DATA=96 EC=18 PAD=0`，`ec_complete=9`。
3. 重新生成全部 PAD/EC：`stripe_seq=9` 回到 5 DATA + 2 EC；新的边界 stripe `stripe_seq=19` 产生 4 个 PAD。最终为 `DATA=96 EC=40 PAD=4`。

三份操作文档都会展示这个边界 PAD 的替换过程。

## 脚本

| 文件 | 用途 |
|---|---|
| `simulate.sh` | 按单个 def 重建 `<DATA_ROOT>/dat/<dataset>/`；两个 def 各执行一次 |
| `gen-plan.py` | 应用 planner：按 channel/40 生成单个 dataset 的 `plan.tsv` |
| `dataset-1.def` | dataset `1177938016` 的仿真/plan 配置 |
| `dataset-2.def` | dataset `1371581520` 的仿真/plan 配置 |
| `pack-serial.sh` | 单个 dataset 的快速串行脚本；默认 `dataset-1.def` |
| `full-pipeline.sh` | 单个 dataset + `4+2` 的旧快速验证脚本；三份新文档不使用 |
| `Dockerfile` / `Makefile` / `docker-test.sh` | `packfs/astro` 旧快速镜像；新 Docker 文档使用 `packfs/cli` |
| `build/cli/scripts` | Docker 文档使用的数据面/元数据面细粒度脚本 |

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `PACKFS_BIN` | `packfs` | packfs 二进制路径 |
| `DATA_ROOT` | `./data` | 仿真数据根目录 |
| `PACKFS_PG_URL` | — | PostgreSQL DSN；arcset/EC 流程必需 |
| `SHARD_MAX_BYTES` | `10MiB` | 快速脚本的 dataset shard 上限 |
| `PARTITION_CAPACITY` | `10GB` | 快速脚本的 arcset 单分区容量 |
| `SKIP_SIMULATE` | — | 非空则跳过数据生成；`SOURCE_ROOT` 必须与 `DATA_ROOT` 不同 |

## 验收标准

- 两个 dataset 各 48 个 planned shard，`mark-built` 校验全部 DATA shard BLAKE3 checksum 通过。
- 两个 dataset 合计 96 个 DATA shard；`shard unpack` 文件数分别为 1920。
- dataset1 完成 PAD/EC 后 `DATA=48 EC=20 PAD=2`，`stripe_seq=9` 为 3 DATA + 2 PAD，arcset 状态 `completed`。
- 追加 dataset2 后 `stripe_seq=9` 变为 5 DATA，PAD 被替换、EC 为 `stale`；中间态 `DATA=96 EC=18 PAD=0`。
- 重新 PAD/EC 后 `arcset show` 输出 `DATA=96 EC=40 PAD=4`。
- `stripes: total=20 data_complete=19 ec_complete=20`。
- `stripe_seq=9` 为 5 DATA + 2 EC；最后一个 stripe 为 1 DATA + 4 PAD + 2 EC，状态 `ec_ready`。
- `arcset complete` 通过，`arcset export` 生成 `arcset.json`。
