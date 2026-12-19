# 对象模型：arcset / dataset / stripe / shard

> 状态：2026-12-07 目标设计。本文定义四类对象、状态、关系、命令分层和 PG 表结构；当前实现与本文的差异见第 10 节。
> 本文是对象模型和 `stripe` 命令的权威文档；命令细节、数据库字段和生命周期以本文为准，其他文档引用本文。
> 关联：[commands-db.md](commands-db.md)、[arcset-lifecycle.md](arcset-lifecycle.md)、[validate.md](validate.md)、[storage-architecture.md](storage-architecture.md)、[shard-location.md](shard-location.md)、[glossary.md](glossary.md)。

## 1. 结论

- 系统有四类核心对象：**arcset**、**dataset**、**stripe**、**shard**。
- 所有权是严格三级结构：`arcset 1─N stripe 1─N shard`。arcset 只直接引用 stripe，stripe 拥有 shard；arcset 与 shard 没有直接关系。
- 命令按平面划分：
  - **控制面（元数据面）**：`dataset`、`arcset`。
  - **数据面**：`shard`（单 shard 或 shard 集合）、`stripe`（单个 stripe；`stripe list` 例外，可列多个）。
- PG 新增 `t_stripe`，让 stripe 成为一等对象；`t_shard` 只引用 `stripe`，不再保留 `arcset` / `group_no` / `stripe_seq`。
- `shard recover` 删除；DATA 恢复统一为 `stripe recover`，EC 修复统一为 `stripe ec`。
- 数据面命令可以读元数据定位，但不写 SQLite/PG；元数据由 `dataset import-*` / `arcset import-*` 写入。

## 2. 对象定义

### 2.1 dataset

| 项目 | 内容 |
|------|------|
| 定义 | 不可变的文件集合，是一个逻辑归档单位 |
| 存储 | 每个 dataset 一个 SQLite，`<dataset_uid>.db` |
| 标识 | `dataset_uid`（UUID）、可选的 `dataset_key` |
| 内含 | `t_file`、`t_segment`、`t_shard`（仅 DATA）、`t_shard_replica`（构建期副本，`mark-built` 清空）；应用可附加自定义表 |
| 全局摘要 | PG `t_dataset_ref`（dataset 摘要）与 `t_dataset_shard_summary`（dataset 级 shard 摘要）；配置 PG 时自动登记，供检索使用 |
| 与 arcset 的关系 | 通过 `t_dataset_ref` + `r_arcset_dataset_ref` 逻辑关联；一个 dataset 最多加入一个 arcset |

dataset SQLite 是构建期元数据：

```text
t_dataset 1─N t_file
t_dataset 1─N t_shard(DATA) 1─N t_segment N─1 t_file
t_shard 1─N t_shard_replica
```

`dataset mark-built` 校验后清空 SQLite 构建期副本记录，并被 `chmod 0444` 冻结；定稿后的 shard 按规范路径定位（全局文件优先，对象存储其次），arcset 临时/额外副本写 PG 并在 `arcset complete` 清空。

### 2.2 shard

| 项目 | 内容 |
|------|------|
| 定义 | 一个物理 shard 文件，类型为 DATA / EC / PAD |
| 存储 | 文件在 POSIX 目录或下游介质；元数据在 dataset SQLite（DATA）和 PG（DATA/EC/PAD） |
| 标识 | PG 内为 `(stripe, pos)`；DATA 另外对应 `(dataset_ref, seq)` |
| 归属 | 恰好属于一个 stripe |
| 副本 | `t_shard_replica`，kind = global / node / object；state = online / offline / staging；dataset 仅构建期，arcset 仅临时/额外位置 |

DATA shard 同时存在于两层元数据：

- dataset SQLite：构建计划、packed 状态、checksum、segment 布局；
- PG：placement、partition、stripe/pos、临时/额外副本。

EC/PAD 只存在于 PG（以及文件系统）。

### 2.3 stripe

| 项目 | 内容 |
|------|------|
| 定义 | 一个条带，包含 `k+m` 个位置 |
| 存储 | PG `t_stripe` + `t_shard` |
| 标识 | `(arcset, group_no, stripe_seq)` |
| 位置 | `0..k-1` 为 DATA 或 PAD；`k..k+m-1` 为 EC |
| 归属 | 恰好属于一个 arcset |
| 关键属性 | `padded_size`、`ec_state` |

stripe 是 EC 编码、PAD、校验和恢复的原子单位：

- 一个 stripe 的 DATA 可以来自不同 dataset；
- 一个 stripe 的 k 个位置在 EC 完成前可以是 DATA 或 PAD；
- 一个 stripe 的 m 个 EC 由该 stripe 的 k 个 DATA 一次编码生成。

### 2.4 arcset

| 项目 | 内容 |
|------|------|
| 定义 | 多个 dataset 的聚合容器，是下游交接单位 |
| 存储 | 全局 PostgreSQL |
| 标识 | `arcset_id`，名称唯一 |
| 内含 | relation（dataset 引用）、stripe、shard、副本 |
| 状态 | status / health；phase、parity 由 stripe 派生 |

arcset 不直接拥有 shard；对 arcset 内 shard 的查询一律经过 stripe。

## 3. 对象关系

```text
t_arcset
  ├── r_arcset_dataset_ref ──> t_dataset_ref ──1──N t_dataset_shard_summary
  └── t_stripe
        └── t_shard
              ├── (DATA) ──> t_dataset_ref
              └── t_shard_replica
```

| 关系 | 基数 | 说明 |
|------|------|------|
| arcset → stripe | 1 : N | stripe 是 arcset 的 placement 子对象 |
| stripe → shard | 1 : N | 一个 stripe 最多 `k+m` 个 shard，每个 pos 一个 |
| shard → dataset_ref | N : 1 | 仅 DATA；EC/PAD 为空 |
| arcset → dataset_ref | 1 : N | 通过 `r_arcset_dataset_ref`；一个 dataset 只能属于一个 arcset |
| shard → replica | 1 : N | 一个 shard 多个物理副本 |
| dataset → file | 1 : N | dataset SQLite |
| dataset → shard(DATA) | 1 : N | dataset SQLite |
| shard(DATA) → segment | 1 : N | dataset SQLite |
| segment → file | N : 1 | dataset SQLite |

明确规则：

1. arcset 与 shard 之间没有直接外键。
2. `t_shard` 只有 `stripe` 一个 placement 父对象。
3. DATA shard 的 `dataset_ref` 必须属于该 stripe 所在 arcset；这是应用层不变量。
4. stripe 不记录 dataset；一个 stripe 可以混合多个 dataset 的 DATA。

## 4. 状态模型

### 4.1 dataset

```text
building ──[dataset mark-built]──> built + frozen（chmod 0444）
```

| 状态 | 含义 | 进入方式 |
|------|------|----------|
| `building` | 计划已写入，shard 尚未全部 packed | `dataset create` |
| `built` | 全部 shard packed，SQLite 冻结 | `dataset mark-built` |

- `frozen` 是文件属性，不是 status 值。
- 没有 `unbuild` / `unfreeze` 命令。
- 构建失败时 dataset 仍停留在 `building`，已 packed 的 shard 不回退。

### 4.2 shard

dataset 层 shard 状态：

```text
planned ──[dataset import-shard]──> packed
```

| 状态 | 含义 |
|------|------|
| `planned` | 只有分组计划和 segment，没有物理文件 |
| `packed` | 物理文件已生成，`file_size` / `checksum` 已记录 |

- `t_shard.state` 只允许 `planned` / `packed`；不声明 `packing` / `failed`。打包失败时 shard 仍为 `planned`，重跑 `shard pack` 即可。
- DATA 已 packed 后不可修改；dataset 冻结后更不可变。

副本状态：

| 状态 | 含义 | 数据面行为 |
|------|------|------------|
| `online` | 可读副本 | 可校验、可作为 survivor |
| `offline` | 离线介质，当前不可读 | 返回 `NEED_STAGE` |
| `staging` | 正在搬运，未完成 | 跳过，等 promote 为 online |

PG 内的 shard 没有独立状态；DATA/EC/PAD 的生命周期由所属 stripe 的 `ec_state` 和位置完整性表达。

### 4.3 stripe

stored 状态：`t_stripe.ec_state`。

| ec_state | 含义 | 进入方式 |
|----------|------|----------|
| `none` | m=0，不需要 EC | 创建 stripe 时 |
| `pending` | 需要 EC，但尚未导入或尚未生成 | `import-data-shard` 新建 stripe |
| `ready` | EC/PAD 已导入，checksum 完整 | `import-parity` |
| `stale` | m>0 且曾有 EC，DATA placement 变化后失效 | `import-data-shard` 替换 PAD；`import-recovered` 改写 DATA |

> `pending` / `ready` 也可以由 `ec_count` 与 `m` 推导；`stale` 无法只靠计数推导，因此保留 `ec_state`。不再增加 `ec_ready` 持久列。

派生状态（由 `v_stripe` 计数和 arcset 的 k/m 计算）：

| 派生状态 | 条件 |
|----------|------|
| `open` | `data_count + pad_count < k` |
| `full` | `data_count + pad_count = k` |
| `ec_ready` | full 且 `ec_count = m` 且 `ec_state = ready` |
| `stale` | `ec_state = stale` |

状态迁移：

```text
import-data-shard（新 stripe）      import-parity
        └──> pending ────────────────> ready
                 ▲                       │
                 │ import-data-shard 替换 PAD / import-recovered 改写 DATA │
                 └──────────────── stale <───────────────────────────┘
```

- `stripe pad` / `stripe ec` 只产出文件和 TSV，不写 `ec_state`。
- `padded_size` 由 `arcset import-parity` 从 TSV 写入 `t_stripe`。
- `import-parity` 写入 EC/PAD 行后，若 EC 行齐全（`ec_count=m`）置 `ready`；只导入 PAD 时保持 `pending`。
- `import-data-shard` 替换 PAD，或 `import-recovered` 改写已有 DATA：若该 stripe 已有 EC 行或 `ec_state=ready/stale`，删除旧 EC 并置 `stale`；若从未有 EC（`pending`），保持 `pending`；m=0 保持 `none`。
- `complete` 要求 m=0 时 `ec_state=none`，m>0 时 `ec_state=ready`。

### 4.4 arcset

```text
building ──[complete]──> completed
    ▲                        │
    └── append 新 dataset ───┘
```

| 状态 | 含义 |
|------|------|
| `building` | 已创建；可以没有 dataset，也可以有 dataset；布局或 EC 未完成 |
| `completed` | 布局完整，可导出；不表示全量 checksum/EC 校验通过 |

- `arcset create` 直接进入 `building`，不再有 `defined`。空 arcset 由 relation 数量派生，不单独设状态。
- `status` 和 `health` 是 arcset 的持久字段。
- `health` 仍表示数据健康，由外部全量校验/恢复编排维护；单 stripe 操作不更新它。
- `append` 从 `completed` 回到 `building`；`complete` 只做元数据检查，不读 shard 文件。

派生展示字段（不落库）：

| 字段 | 派生方式 |
|------|----------|
| `build_phase` | m>0 时：有 open stripe → `data`；全部 full 但有 pending/stale → `ec`；否则 `none`。m=0 时 import-data-shard 完成后为 `none` |
| `parity_degraded` | 存在 `ec_state in (pending, stale)` 的 stripe，或 m>0 时 EC 行不齐 |

`build_phase` / `parity_degraded` 仅供 `arcset show` / `list` / `export` 和 API 查询时计算，不存 `t_arcset`，避免与 stripe 状态双写。

## 5. 命令分层

### 5.1 控制面：dataset / arcset

控制面命令写元数据，不读写 shard 内容。

| 命令 | 对象 | 作用 | 状态影响 |
|------|------|------|----------|
| `dataset create` | dataset | 扫描源目录，写计划 | `building`，shard=planned |
| `dataset import-shard` | dataset | 消费 `shards.tsv` / `replicas.tsv` | shard=packed，构建期副本登记 |
| `dataset add-replica` / `remove-replica` | dataset | 构建期副本登记/删除（`built` 后拒绝） | 仅构建期副本 |
| `dataset mark-built` | dataset | 全部 packed 后冻结 | `building → built` |
| `dataset list-shards` / `list` | dataset | 只读查询 | 无 |
| `arcset create` | arcset | 建 arcset、容量和分区参数 | `building` |
| `arcset append` | arcset | 注册 dataset relation | `building`；`completed → building` |
| `arcset import-data-shard` | arcset | 登记一个 packed DATA shard 的 placement | 创建 stripe，`ec_state=pending` 或 `none`；替换 PAD 时已有/曾有 EC 为 `stale`，否则 `pending` |
| `arcset import-recovered` | arcset | 导入 `stripe recover` 的 DATA 元数据 | 更新已有 DATA 行；m>0 且已有/曾有 EC 置 `stale`，否则 `pending` |
| `arcset import-parity` | arcset | 导入 EC/PAD 元数据 | EC 行齐全后 `ready`；仅 PAD 保持 `pending` |
| `arcset add-replica` / `remove-replica` | arcset | 临时/额外副本登记/删除（跳过规范默认路径） | 仅临时/额外副本 |
| `arcset complete` | arcset | 检查 stripe/shard 布局并清空 PG 副本 | `building → completed` |
| `arcset expand` | arcset | 增加 group 和容量 | 不改变 status |
| `arcset export` | arcset | 生成 `arcset.json` | 要求 `completed` |
| `arcset list` / `show` | arcset | 只读查询 | 无 |

### 5.2 数据面：shard / stripe

数据面命令执行 shard 文件 I/O 或只读查询，输出 TSV/JSON 元数据；可以只读元数据定位，但不写 SQLite/PG。

| 命令 | 对象 | 作用 |
|------|------|------|
| `shard pack` | 一个 DATA shard | 按 dataset 计划打包一个 shard |
| `shard preload` | 一个 DATA shard | 对已有 shard 文件计算 checksum |
| `shard unpack` | 一个或一组 DATA shard | 还原原始文件 |
| `shard copy` | 一组 shard | 在 POSIX 可见 root 之间复制 |
| `shard verify` | 一组 shard | 逐副本校验大小/checksum；arcset 作用域支持 stripe/pos 过滤 |
| `shard path` | 一组 shard | 逻辑 shard → 物理副本路径 |
| `stripe list` | arcset 内多个 stripe | 只读列出 stripe 及派生状态 |
| `stripe show` | 一个 stripe | 只读展示完整位置布局 |
| `stripe pad` | 一个 stripe | 为缺失的 DATA 位置生成 0 字节 PAD |
| `stripe ec` | 一个 stripe | 一次读取 k 个 DATA，一次生成 m 个 EC |
| `stripe validate` | 一个 stripe | 校验 DATA/PAD，不读 EC |
| `stripe recover` | 一个 stripe | 一次重建该 stripe 的全部坏 DATA |

删除的命令：

- `shard recover`：DATA 恢复改由 `stripe recover` 完成，EC 修复由 `stripe ec` 完成。
- `arcset validate` / `arcset recover`：改为 `stripe validate` / `stripe recover`。
- `shard ec` / `shard pad`：改为 `stripe ec` / `stripe pad`。
- `arcset import-shard`：普通 DATA 用 `arcset import-data-shard`，恢复 DATA 用 `arcset import-recovered`。
- `arcset import-ec`：改名为 `arcset import-parity`，因为它同时导入 EC 和 PAD。
- `arcset list --id`：与 `arcset show` 重复，删除该模式。

`stripe` 统一参数：

```sh
packfs stripe list --arcset-id=ID [--group=G] [--state=open|full|ec_ready|stale] [--limit=N] [--offset=N] [--json]
packfs stripe show --arcset-id=ID [--group=0] --stripe-seq=N [--json]
packfs stripe pad --arcset-id=ID [--group=0] --stripe-seq=N [--output-dir=DIR] [--metadata-out=DIR]
packfs stripe ec --arcset-id=ID [--group=0] --stripe-seq=N [--ec-chunk-size=8MiB] [--output-dir=DIR] [--metadata-out=DIR]
packfs stripe validate --arcset-id=ID [--group=0] --stripe-seq=N
packfs stripe recover --arcset-id=ID [--group=0] --stripe-seq=N [--ec-chunk-size=8MiB] [--output-dir=DIR] [--metadata-out=DIR]
```

约束：

- `stripe list` 是只读查询，可以返回多个 stripe；其他 `stripe` 数据命令一次只处理一个 stripe，全量循环由外部流水线完成。
- `stripe show` 只读，不写 PG，不改文件。
- `stripe ec` 必须一次生成全部 m 个 EC，不允许按单个 EC 位置拆成 m 次调用。
- `stripe ec` 要求 stripe 已 full，且 PAD 文件已由 `stripe pad` 创建；缺失时直接报错。
- `stripe recover` 要求 stripe 已 full；只重建 DATA，不重建 EC。
- `stripe pad` / `stripe ec` / `stripe recover` 输出 `shards.tsv` + `replicas.tsv`：EC/PAD 由 `arcset import-parity` 入库，恢复的 DATA 由 `arcset import-recovered` 入库。

## 6. 数据流

```text
dataset create
  -> shard pack / shard preload
  -> dataset import-shard
  -> dataset mark-built

arcset create
  -> arcset append
  -> arcset import-data-shard
       -> 创建 t_stripe
       -> 写入 t_shard(DATA)
       -> ec_state=pending（m>0）或 none（m=0）

m>0:
  stripe pad  -> arcset import-parity   （PAD 行）
  stripe ec   -> arcset import-parity   （EC 行，ec_state=ready）

校验与恢复（按 stripe 循环）:
  stripe list / stripe show
  stripe validate
    -> 失败: stripe recover -> arcset import-recovered
    -> EC 损坏: stripe ec -> arcset import-parity

arcset complete
  -> arcset export -> arcset.json
```

要点：

- `arcset import-data-shard` 只要求 dataset 中 shard 已 packed，不要求 dataset 已 built。
- 数据面输出 TSV，控制面导入；同一 stripe 的重跑必须幂等。
- `stripe ec` 读取每个 DATA 一次，写入 m 个 EC；EC checksum 在写时计算。
- `stripe recover` 先校验 k+m 个位置，选 k 个有效 survivor，再重建全部坏 DATA。

## 7. PG 表设计

### 7.1 `t_stripe`

```sql
CREATE TABLE t_stripe (
  id BIGSERIAL PRIMARY KEY,
  arcset BIGINT NOT NULL REFERENCES t_arcset(id) ON DELETE CASCADE,
  group_no INTEGER NOT NULL,
  stripe_seq INTEGER NOT NULL,
  padded_size BIGINT NOT NULL DEFAULT 0,
  ec_state TEXT NOT NULL DEFAULT 'none'
    CHECK (ec_state IN ('none','pending','ready','stale')),
  metadata JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (arcset, group_no, stripe_seq)
);

CREATE INDEX idx_t_stripe_arcset ON t_stripe(arcset);
CREATE INDEX idx_t_stripe_ec_state ON t_stripe(arcset, ec_state);
```

字段说明：

| 字段 | 说明 |
|------|------|
| `arcset` | stripe 唯一归属 |
| `group_no` / `stripe_seq` | stripe 标识 |
| `padded_size` | 该 stripe 的最大 DATA 大小，EC 编码/恢复使用 |
| `ec_state` | EC 生命周期状态 |
| `metadata` | 预留的 stripe 级扩展信息 |

创建时机：

- `arcset import-data-shard` 首次为 `(arcset, group_no, stripe_seq)` 放置 DATA 时创建；
- `arcset import-parity` 导入 PAD/EC 时要求 stripe 已存在；
- `arcset import-recovered` 只更新已有 DATA 行，不创建新 stripe；
- `arcset append` 不创建 stripe。

### 7.2 `t_shard` 目标形态

```sql
CREATE TABLE t_shard (
  id BIGSERIAL PRIMARY KEY,
  stripe BIGINT NOT NULL REFERENCES t_stripe(id) ON DELETE CASCADE,
  dataset_ref BIGINT REFERENCES t_dataset_ref(id) ON DELETE CASCADE,
  dataset_key TEXT,
  seq INTEGER,
  type TEXT NOT NULL CHECK (type IN ('DATA','EC','PAD')),
  logical_path TEXT NOT NULL,
  file_size BIGINT NOT NULL DEFAULT 0,
  checksum TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  partition INTEGER NOT NULL,
  pos INTEGER NOT NULL CHECK (pos >= 0),
  last_check TIMESTAMPTZ,
  CHECK (
    (type = 'DATA' AND dataset_ref IS NOT NULL
       AND dataset_key IS NOT NULL AND seq IS NOT NULL) OR
    (type IN ('EC','PAD') AND dataset_ref IS NULL
       AND dataset_key IS NULL AND seq IS NULL)
  )
);

CREATE UNIQUE INDEX ux_t_shard_stripe_pos
  ON t_shard(stripe, pos);
CREATE UNIQUE INDEX ux_t_shard_stripe_logical
  ON t_shard(stripe, logical_path);
CREATE UNIQUE INDEX ux_t_shard_data_seq
  ON t_shard(dataset_ref, seq) WHERE type = 'DATA';
CREATE INDEX idx_t_shard_stripe ON t_shard(stripe);
CREATE INDEX idx_t_shard_dataset_ref ON t_shard(dataset_ref);
CREATE INDEX idx_t_shard_partition ON t_shard(partition);
```

与当前 schema 的差异：

- 删除 `arcset`：归属由 `stripe -> arcset` 表达。
- 删除 `group_no` / `stripe_seq`：由 `t_stripe` 表达。
- 保留 `partition` 作为不可变 placement 缓存，便于容量统计和索引；也可以由 `stripe + pos + layout` 派生。
- 保留 `dataset_key` 作为不可变冗余，便于命名和查询；可由 relation 派生。

### 7.3 `v_stripe` 视图

```sql
CREATE VIEW v_stripe AS
SELECT s.id, s.arcset, s.group_no, s.stripe_seq,
       s.padded_size, s.ec_state,
       count(*) FILTER (WHERE sh.type = 'DATA') AS data_count,
       count(*) FILTER (WHERE sh.type = 'EC')   AS ec_count,
       count(*) FILTER (WHERE sh.type = 'PAD')  AS pad_count,
       min(sh.pos) AS min_pos,
       max(sh.pos) AS max_pos
FROM t_stripe s
LEFT JOIN t_shard sh ON sh.stripe = s.id
GROUP BY s.id;
```

完整性判断由应用使用 arcset 的 k/m 计算：

- `open`：`data_count + pad_count < k`
- `full`：`data_count + pad_count = k`
- `ec_ready`：`full AND ec_count = m AND ec_state = 'ready'`

不把 `data_count` / `ec_count` / `pad_count` 存入 `t_stripe`，避免与 `t_shard` 双写。

### 7.4 约束与索引

关键约束：

| 约束 | 目的 |
|------|------|
| `t_stripe UNIQUE (arcset, group_no, stripe_seq)` | 一个 arcset 内 stripe 唯一 |
| `t_shard UNIQUE (stripe, pos)` | 一个 stripe 每个位置一个 shard |
| `t_shard UNIQUE (dataset_ref, seq) WHERE type='DATA'` | 一个 dataset 的 seq 只出现一次；dataset 只能属于一个 arcset |
| `t_shard UNIQUE (stripe, logical_path)` | stripe 内 logical_path 唯一 |

说明：

- `(arcset, logical_path)` 的全局唯一性不再由 `t_shard` 直接约束；由命名规则 + 导入校验保证。若必须 DB 级强制，可在 `t_shard` 保留不可变 `arcset` 冗余列，仅用于唯一索引，不建立外键关系。
- DATA 的 `dataset_ref` 必须属于 stripe 所在 arcset；这是应用层不变量，因为严格层级下 `t_shard` 不再携带 `arcset`。
- `DATA pos < k`、`EC pos >= k`、`PAD pos < k` 由应用校验；`k` 在 arcset 元数据中，无法用普通 CHECK 约束。

查询模式：

```sql
-- arcset 级 shard 统计
SELECT sh.type, count(*)
FROM t_shard sh
JOIN t_stripe s ON s.id = sh.stripe
WHERE s.arcset = $1
GROUP BY sh.type;

-- stripe 级 shard 列表
SELECT * FROM t_shard WHERE stripe = $1 ORDER BY pos;
```

### 7.5 `ec_state` 迁移

| 事件 | 变更 |
|------|------|
| `arcset import-data-shard` 新建 stripe，m>0 | `pending` |
| `arcset import-data-shard` 新建 stripe，m=0 | `none` |
| `arcset import-data-shard` 替换 PAD，或 `import-recovered` 改写 DATA | 已有/曾有 EC 时 `stale`；从未有 EC 时 `pending`；m=0 保持 `none` |
| `arcset import-parity` 成功写入 EC/PAD；EC 行齐全 | `ready` |
| `arcset import-parity` 只写入 PAD | 保持 `pending` |
| EC 行被删除或校验失败 | 曾 `ready` 为 `stale`；否则保持 `pending` |
| `arcset complete` | 要求 m=0 为 `none`，m>0 为 `ready` |

数据面命令不写 `ec_state`；`stripe ec` 只读 `ec_state` 和 shard，生成文件后由 `arcset import-parity` 更新状态。

### 7.6 arcset 派生字段

`t_arcset` 只保留 `status` 和 `health`，不存 `build_phase` / `parity_degraded`。目标列：

```sql
CREATE TABLE t_arcset (
  id BIGSERIAL PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  label TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'building'
    CHECK (status IN ('building','completed')),
  health TEXT NOT NULL DEFAULT 'ok'
    CHECK (health IN ('ok','degraded','failed')),
  current_path TEXT,
  last_check TIMESTAMPTZ,
  comment TEXT
);
```

派生查询：

```sql
-- parity_degraded（m>0 时还应检查 ec_count = m）
EXISTS (
  SELECT 1 FROM t_stripe s
  WHERE s.arcset = a.id
    AND s.ec_state IN ('pending','stale')
);

-- build_phase
-- 有 open stripe -> data
-- 全部 full 但有 pending/stale -> ec
-- 否则 none
```

- `status`：`building` / `completed`；`arcset create` 直接进入 `building`，没有 `defined`。
- `health`：`ok` / `degraded` / `failed`，由外部全量校验/恢复编排维护；单 stripe 操作不更新。
- `arcset show` / `arcset list` / `arcset export` 在查询时通过 `v_stripe` 派生 `build_phase` / `parity_degraded`；这些是展示字段，不是持久状态。

## 8. 不变量

1. 一个 stripe 恰好属于一个 arcset；一个 shard 恰好属于一个 stripe。
2. arcset 与 shard 没有直接外键；所有 arcset 级 shard 查询经过 stripe。
3. 一个 stripe 每个 pos 最多一个 shard；位置范围 `0..k+m-1`。
4. DATA 在 `0..k-1`，EC 在 `k..k+m-1`，PAD 在 `0..k-1`。
5. DATA shard 的 `dataset_ref` 必须属于该 stripe 所在 arcset。
6. DATA packed 后不可修改；dataset built 后 SQLite 冻结。
7. DATA/EC shard 必须有 BLAKE3 checksum；PAD 必须是 0 字节。
8. `ec_state` 只由控制面 `import-data-shard` / `import-recovered` / `import-parity` 更新。
9. `stripe ec` 一次读取 k 个 DATA，一次生成 m 个 EC；不允许按单个 EC 重复读 DATA。
10. `stripe recover` 只重建 DATA；EC 修复用 `stripe ec`。
11. `complete` 在 m>0 时要求所有 stripe full 且 `ec_state=ready`；m=0 时只要求 DATA 行完整，最后 stripe 可以不满。不读 shard 文件。
12. 数据面命令不写 SQLite/PG；元数据由 `dataset import-*` / `arcset import-*` 写入。
13. 无跨库外键；dataset 与 PG 用 `dataset_uid` + `seq` 逻辑关联。
14. `stripe pad` 是 PAD 文件的唯一创建者；`stripe ec` 不隐式创建 PAD，缺失时直接报错。
15. `t_shard.state` 只有 `planned` / `packed`；`packing` / `failed` 不是持久状态。

## 9. 失败与恢复

```text
stripe validate
  ├── DATA 失败
  │     -> stripe recover
  │          校验 k+m 个位置，选 k 个 survivor
  │          重建全部坏 DATA
  │          -> arcset import-recovered --metadata-dir
  │
  ├── EC 失败或缺失
  │     -> stripe ec
  │          -> arcset import-parity
  │
  └── PAD 缺失
        -> stripe pad
             -> arcset import-parity
```

恢复顺序：

1. 先跑 `stripe validate` 确认 DATA 失败位置。
2. `stripe recover` 需要 stripe 已 full；open stripe 先确认是否应补齐 PAD。
3. `stripe recover` 只输出 DATA；EC 不重建，恢复后按需 `stripe ec`。
4. 任何数据面输出都必须通过 `arcset import-*` 入库；否则 PG 不知道新文件。

## 10. 迁移记录

本文设计已落到代码。下列旧形态已移除：

| 项目 | 旧实现 | 当前实现 |
|------|----------|----------|
| stripe 表 | 无，stripe 由 `t_shard(group_no, stripe_seq, pos)` 隐式表达 | 新增 `t_stripe` |
| `t_shard` 归属 | 直接引用 `arcset`，并带 `group_no` / `stripe_seq` | 只引用 `stripe` |
| EC/PAD 命令 | `shard ec` / `shard pad` | `stripe ec` / `stripe pad` |
| 校验/恢复命令 | `arcset validate` / `arcset recover` | `stripe validate` / `stripe recover` |
| 单 shard 恢复 | `shard recover --target=data/ec/all` | 删除；DATA 用 `stripe recover`，EC 用 `stripe ec` |
| DATA 导入 | `arcset import-shard` + `import-data` | `import-data-shard`（普通） + `import-recovered`（恢复） |
| EC/PAD 导入 | `arcset import-ec` | `arcset import-parity` |
| `build_phase` | `t_arcset` 持久列 | 查询时由 stripe 派生，不落库 |
| `parity_degraded` | `t_arcset` 持久列 | 查询时由 stripe `ec_state` 派生，不落库 |
| `import-parity` 后 parity | 不清零 | 置 `ec_state=ready`，派生值自动恢复 |
| arcset 状态 | `defined` / `building` / `completed` | `building` / `completed`；`defined` 删除 |
| dataset shard 状态 | `planned` / `packing` / `packed` / `failed` | 仅 `planned` / `packed` |
| 命令命名空间 | dataset / arcset / shard | dataset / arcset / shard / stripe；stripe 增加 list/show |
| `shard copy --move` | 支持 | 删除；复制后由外部 `rm` 完成 |

`commands-db.md`、`validate.md`、`arcset-lifecycle.md` 与本文同步；`t_stripe`、`stripe` 命令和导入命令均已实现。

## 11. 待决问题

1. `logical_path` 的 arcset 级唯一性：用应用校验，还是在 `t_shard` 保留 `arcset` 冗余列做 DB 唯一索引。
2. `partition` 是否保留为 `t_shard` 列；保留便于索引和容量统计，删除则完全派生。
3. `health` 是否下移到 stripe 级；当前保留 arcset 级，由外部编排维护。
4. `ec_k` / `ec_m` 是否从 arcset metadata 提升为列；提升后视图和约束更容易表达。
5. WebUI/REST API 是否继续暴露 `build_phase` / `parity_degraded` 同名字段；可以保留为派生展示字段，但不重新落库。
6. WebUI pipeline step 名是否从 `shard.ec` / `shard.pad` / `arcset.validate` 改为 `stripe.*`。
7. 孤儿 shard 扫描是否由 `fsck` 的 arcset 级扩展实现；不放在 `stripe` 命令中。
8. `object` URI / `staging` 副本在 stripe 级恢复中的取回流程（`offline` 副本类型已移除）。
