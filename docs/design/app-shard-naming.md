# 应用自定义 shard 计划

> 2026-12-08 定稿。自定义计划作为 `dataset create` 的可选输入；平台不解析应用命名规则，也不提供独立的 apply/import 命令。

## 1. 目标

- 平台缺省仍按 `dataset_seq` 生成 shard 名（`0000.<format>`）。
- 应用需要自定义分组、shard 名称或扩展名时，由应用脚本在创建前生成 plan 文件。
- `dataset create --plan-file=plan.tsv` 消费 plan；不传时生成默认计划。
- 平台只校验文件映射、名称、offset/size 和完整性，不解析时间、channel、格式、扩展名。
- 新增应用只需写 planner 脚本，不需要修改 packfs core。
- WebUI 只增加一个通用的可选 `plan_file` 路径，不增加命名规则字段。

## 2. 命令

```sh
# 1. 应用脚本生成 plan.tsv（任何语言）

# 2a. 默认计划
packfs dataset create \
  --root-dir=... \
  --dataset-db=... \
  --shard-max-bytes=...

# 2b. 自定义计划
packfs dataset create \
  --root-dir=... \
  --dataset-db=... \
  --shard-max-bytes=... \
  --plan-file=plan.tsv

# 3. 数据面不变
packfs shard pack --dataset-db=... --dataset-seq=N --metadata-out=...
packfs dataset import-shard ...
packfs dataset mark-built ...
```

- 不传 `--plan-file` 时行为与现在完全一致。
- 不再提供 `--no-plan`、`plan-out`、`import-plan` 或 `apply-plan`。
- dataset 只创建一次，plan 在创建时决定；创建后改计划需要重建 dataset。确有后续需求时再增加独立命令。

## 3. plan.tsv 格式

```text
# packfs-plan v1
shard_name	file_path	offset	size
1177940019_1177940058_ch133.tar.zst	1177938016_1177940019_ch133.dat	0	0
1177940019_1177940058_ch133.tar.zst	1177938016_1177940020_ch133.dat	0	0
1177940059_1177940098_ch133.tar.zst	1177938016_1177940059_ch133.dat	0	0
```

规则：

- 首行 `# packfs-plan v1` 固定；plan 在 dataset 创建前生成，因此不包含 `dataset_uid`。
- 表头必须为 `shard_name\tfile_path\toffset\tsize`。
- 同一个 `shard_name` 的多行必须连续出现，组成一个 shard；shard 顺序按块顺序分配 `dataset_seq`（0..N-1），块内行顺序即 segment 顺序。
- `file_path` 是相对 dataset 根的路径，必须与扫描出的 `t_file.file_path` 完全一致。
- 文件是否跨 shard 不增加独立字段：同一 `file_path` 在多个 `shard_name` 中出现即表示跨 shard；不跨 shard 时不得拆分。
- `offset=0,size=0` 表示完整文件；`offset>0` 时必须给出 `size>0`。
- `size` 是原始文件字节数，不是压缩后大小。
- `shard_name` 只允许单层文件名，不允许路径分隔符；`shard_name` 和 `file_path` 都不允许制表符或换行。
- `file_path` 不能是绝对路径，也不能包含 `..`。
- 同一 shard 内不允许重复的 `(file_path, offset, size)`。
- 每个 shard 至少一个 segment；整个文件至少一行数据。
- 扫描出的每个源文件必须被 segment 完整覆盖：区间从 0 到 `file_size`，不能有洞或重叠。只出现部分字节不算覆盖。
- `size=0` 只有在 `offset=0` 时表示完整文件；否则必须显式给出 `size`。
- 每个 shard 内所有 segment 的有效原始字节数之和不得超过 `shard_max_bytes`。
- `bin` 默认划分策略：不大于 `shard_max_bytes` 的文件不拆分，放不下时提前关闭当前 shard（允许未填满）；只有大于 `shard_max_bytes` 的文件才从新 shard 开始按上限切分，最后一个余量 shard 可继续接纳后续能完整放入的小文件。
- `tar`/`iso` 不允许拆文件：segment 必须 `offset=0` 且为完整文件；文件大于 `shard_max_bytes` 时创建阶段直接报错。

## 4. 校验与原子性

`dataset create --plan-file` 在写入 dataset 前完成：

- plan 版本、表头、行列数合法；
- 所有 `file_path` 都能映射到扫描出的文件；
- 所有扫描出的文件都在 plan 中出现；
- `offset`、`size` 不越界，segment 不重复；
- `shard_name` 非空、无路径分隔符，且同一 `shard_name` 的行连续出现；
- 每个 shard 的有效原始字节数之和不超过 `shard_max_bytes`；
- `tar`/`iso` 不允许部分文件 segment 或拆分文件，文件不得大于 `shard_max_bytes`；
- 分配出的 `dataset_seq` 连续。

任何一项失败，`dataset create` 失败，不能留下半个 dataset。实现上应先扫描并校验，再创建 dataset、文件记录和 shard/segment 计划；必要时使用临时 DB 或事务。

不传 `--plan-file` 时，平台按 `bin` 的“不拆普通文件、只拆超限文件”策略生成默认 `<seq>.<format>` 计划。

## 5. 平台缺省计划

`dataset create` 缺省生成 `<seq>.<format>` 名称并把计划写入 SQLite；`bin` 下普通文件不拆分，只有超过 `shard_max_bytes` 的文件才跨 shard，`tar`/`iso` 遇到超限文件在创建阶段报错。平台不导出默认 plan 文件。

如果应用需要“基于默认计划再修改”，暂时需要自己重新生成完整 plan；后续确有需求时再增加独立的 `dataset export-plan`，不要塞回 create。

## 6. astro 应用示例

应用规则（不是平台规则）：

- 源文件目录：`<dat>/<ds>/`；文件名：`<ds>_<ts>_ch<channel>.dat`，每个文件 1 秒。
- plan 的 `file_path` 相对 `<dat>/<ds>/`，即 `<ds>_<ts>_ch<channel>.dat`。
- 每 channel 每 40 个文件一个 shard。
- shard 名：`<start_ts>_<end_ts>_ch<channel><ext>`。
- `start_ts` 是首个文件的时间戳，`end_ts` 是最后一个文件的时间戳，右闭区间。
- `tar+zstd` 用 `.tar.zst`，`bin+zstd` 用 `.bin.zst`。

流程：

```sh
python3 examples/astro/gen-plan.py \
  --def examples/astro/dataset-1.def \
  --root-dir=/data/astro/dat/1177938016 \
  --output=plan.tsv

packfs dataset create \
  --root-dir=/data/astro/dat/1177938016 \
  --dataset-db=... \
  --shard-max-bytes=... \
  --plan-file=plan.tsv
```

`--root-dir` 是单个 dataset 目录，不是包含多个 dataset 的父目录；plan 的 `file_path` 相对该目录。planner 由应用/CI 自己运行；平台不执行脚本。

## 7. WebUI

WebUI 增加一个通用的可选字段：

```text
plan_file: /path/to/plan.tsv
```

- `New Dataset` 和 `New Pipeline` 都可以传；不传时使用默认计划。
- WebUI 只读该路径并传给 `dataset create`，不执行 planner，不解析命名规则，不增加 `shard_name_template`、时间正则或扩展名字段。
- `full_pipeline` 可以在创建 dataset 时使用自定义 plan，然后继续 pack/arcset/EC。
- plan 文件必须对 WebUI 进程可见；路径不存在或校验失败时 job 失败，不能留下半个 dataset。

这样 CLI、Docker、WebUI 都可以使用同一份预生成 plan，不需要为自定义计划单独引入 WebUI job 类型。

## 8. 不做

- 不在平台 core 增加 `shard_name_template`、时间正则、扩展名推导或按应用分支。
- 不提供平台执行 planner 脚本的入口；脚本由应用/CI 自己运行。
- 不增加 `--no-plan`、`plan-out`、`import-plan`、`apply-plan`。
- 不增加 WebUI 的命名规则字段；只接受通用 `plan_file` 路径。
- 暂不引入 JSON、JSONL 或 plan DSL；先用 TSV，确有需要再扩展版本。

## 9. 实施顺序

1. `dataset create --plan-file` 解析、校验，并与 dataset 创建保持原子性。
2. 测试：默认计划不变、合法 plan、非法 plan 回滚、文件遗漏、重复名称、offset 越界。
3. WebUI 的 `New Dataset` / `New Pipeline` 增加 `plan_file` 字段并透传。
4. `examples/astro` 增加 planner 脚本；`simulate.sh` 改为单秒源文件名。
5. 更新 CLI/Docker/WebUI 文档，重跑三条路径。
