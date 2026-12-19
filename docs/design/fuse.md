# 文件系统（fs）设计

> 状态：正式设计（2026-11-14）。已确认并实现。
> 实现状态：shard 写入/解包、FUSE bin/tar 读取、fsck、OS 挂载表、dataset 源目录发现、arcset `--dataset-db-dir`、API/WebUI 文件系统页签已落地。2026-11-14 已在 Linux FUSE3 环境完成真实挂载验收：dataset/arcset 读取、跨 shard 文件、写拒绝、`fs list`/`fs umount` 均通过；本机 macOS + osxfuse 环境仍无法完成挂载，但不影响 Linux 验收。
> 范围：`packfs fs mount/umount/list/fsck` 与只读 FUSE。
> 非目标：ISO 新功能、下游介质、介质写入、外部流水线、跨节点文件同步。
> 存储基础：[storage-architecture.md](storage-architecture.md)；arcset 生命周期：[arcset-lifecycle.md](arcset-lifecycle.md)。
>
> 2026-12 定位设计：副本类型为 `global`/`node`/`object`（移除 `offline`）；dataset 构建期 SQLite 副本优先，定稿后按规范路径回退（全局文件优先，对象存储其次），已注册 arcset 时回退 arcset 布局/PG 临时副本；`object` URI 返回 NEED_STAGE。见 [shard-location.md](shard-location.md)。

## 1. 现状

### 1.1 已实现功能

| 能力 | 状态 | 说明 |
|------|------|------|
| `fs mount --source-root` / `--dataset-db` | 已实现 | 从目录发现扁平 `*.db` 或固定目录 `<dataset_key>/dataset.db`，或显式指定 dataset SQLite，构建索引 |
| `fs mount --arcset-id` | 已实现 | 读 PG 的 arcset / relation / shard，再打开各 dataset SQLite，拼出 `<dataset_key>/<file_path>`；`--dataset-db-dir` 支持扁平或固定目录 |
| `fs list` | 已实现 | 读取本机 OS 挂载表中的 packfs 挂载；支持 `--json` |
| `fs umount` | 已实现 | 校验 packfs 挂载后调用 `fusermount3` / `fusermount` / `umount` |
| `fs fsck` | 已实现 | dataset / arcset 只读检查，支持 `--checksum`、`--ec`、`--json` |
| FUSE 只读读取 | 已实现（bin/tar） | bin 支持跨 shard 大文件；tar 使用 payload offset；iso 不纳入新功能 |
| 真实挂载验收 | 已通过（Linux） | Linux FUSE3：dataset/arcset 挂载、跨 shard 读取、写拒绝、`fs list`/`fs umount` |
| 挂载记录 | 已移除 | 不写数据库；`t_fs_mount` 废弃；OS 挂载表为权威状态 |
| API | 已实现 | `GET /api/fs/mounts`、`POST /api/fs/fsck` |
| WebUI | 已实现 | 文件系统页签：挂载列表 + fsck |
| 自动测试 | 已实现 | 索引、bin/tar 读取、跨 shard、Open 检查、fsck、PG 集成 |

### 1.2 设计前的问题与处理

> 下表记录设计前发现的问题，作为设计输入。截至 2026-11-14，除 F5（ISO 非目标）和 F14（shard 级压缩限制）外均已处理；真实 mount 已在 Linux FUSE3 环境验收通过。

| 编号 | 严重度 | 问题 | 位置 / 原因 |
|------|--------|------|-------------|
| F1 | P0 | 大文件拆分为多个 shard 时，读取源文件没有按 `FileOffset` 定位，每个 shard 都保存文件开头内容 | `internal/shard/make_bin.go`、`make_tar.go`、`make_iso.go` 都从文件头读取 |
| F2 | P0 | `t_segment.file_offset` 固定写 0，跨 shard 文件无法按文件内偏移排序 | `make_bin.go`、`make_tar.go`、`make_iso.go` 的 segment 构造 |
| F3 | P0 | tar segment 的 offset 记录的是 tar header 起点，不是 payload 起点；FUSE 直接按 offset 读会读到 header | `internal/shard/make_tar.go` 在 `WriteHeader` 前取 offset |
| F4 | P0 | FUSE 索引按 shard 内 offset 排序，不是按文件内 `file_offset` 排序 | `internal/fuse/index.go`、`internal/fuse/arcset.go` |
| F5 | P0 | ISO segment 没有记录 offset | `internal/shard/make_iso.go` |
| F6 | P0 | `Open` 不检查 shard 是否存在，也不拒绝写打开；错误延迟到 `Read` | `internal/fuse/fuse.go` |
| F7 | P1 | `zstd_seekable` 等未实现压缩被静默按“不压缩”处理 | `internal/shard/make.go` |
| F8 | P1 | replica `root` / `current_path` 可能是相对路径，挂载进程 cwd 不同就读不到 | `internal/datasetops`、`internal/arcsetops` |
| F9 | P1 | dataset 挂载不校验 `status=built` | `cmd/cli/fs/fs.go` |
| F10 | P1 | `fs umount` 不先确认挂载点是否属于 packfs | `cmd/cli/fs/fs.go` |
| F11 | P1 | 挂载记录进程崩溃后留 stale 记录，`mount_point` 唯一约束阻塞重挂 | 当前只在正常退出时删除记录 |
| F12 | P1 | `fs fsck` 未实现 | `cmd/cli/fs/fs.go` |
| F13 | P1 | API / WebUI 缺 fsck，挂载记录语义不完整 | `cmd/webui/handler/fs.go`、`cmd/webui/frontend/` |
| F14 | P2 | shard 级压缩每次读取都完整解压整个 shard | `internal/fuse/fuse.go` |
| F15 | P2 | Linux 只查找 `fusermount`，没有兼容 `fusermount3` | `cmd/cli/fs/fs.go` |

> F1/F2/F3/F4 是同一组数据正确性问题：shard 写入侧丢失文件内偏移，FUSE 和 `shard unpack` 无法正确重建文件。

## 2. 与 dataset / arcset 两层架构的关系

- dataset SQLite 是 `file → segment → DATA shard` 的权威来源。
- PG 是 arcset 布局、DATA/EC/PAD 清单、容量和健康状态的权威来源。
- 跨库没有外键，只使用 `dataset_uid` + `seq` 逻辑关联。
- 一个 dataset 只加入一个 arcset；需要第二份归档时重新创建 dataset。
- dataset SQLite 在 `dataset mark-built` 后冻结；`arcset import-data-shard`/`import-recovered` 只写元数据，不移动 DATA shard。
- `append` 保证 dataset 与 arcset 的 `format` / `compress` / `shard_max_bytes` 一致。
- 同一 arcset 的控制面操作由外部 router 串行化；packfs 不内置 arcset 锁。
- FS 只读；不修改 dataset SQLite、PG arcset 布局或 shard 文件。

由此确定：

1. dataset 挂载按 `location.ResolveDataset` 解析 DATA shard：构建期 SQLite 副本 → 全局文件规范路径（dataset/arcset）→ 对象存储规范路径 → PG 临时副本/仍不可用 NEED_STAGE；PG 未配置时不访问 arcset/PG。
2. dataset 挂载不要求 PostgreSQL，也不写挂载记录。
3. arcset 挂载需要 PostgreSQL 读取布局；dataset SQLite 路径可以按 `--dataset-db-dir` 覆盖。
4. `dataset_ref.sqlite_path` 和 arcset 目录（`$STORE_ROOT/arcsets/<arcset_key>/`）必须对执行挂载的节点可见；跨节点共享由外部系统负责。
5. `t_fs_mount` 不再作为新挂载的权威状态，标记废弃；现有表和历史数据保留，不做破坏性迁移。

## 3. 总体架构

```text
CLI: packfs fs mount / umount / list / fsck
                    │
            internal/fsops
            （解析目标、索引、OS 挂载表、fsck 入口）
               │                 │
      internal/fuse        arcset.PGStore
      （节点/目录树/读取）   （arcset / relation / shard）
               │
      ┌────────┴────────┐
      │                 │
dataset SQLite      shard 文件
（只读）             （工作目录）
```

| 包 | 职责 |
|----|------|
| `internal/fuse` | 低层 FUSE 节点、索引、目录树、segment 读取；不处理 CLI 参数和挂载记录 |
| `internal/fsops` | 解析 dataset / arcset、构建索引、检查前置条件、OS 挂载表、卸载 |
| `internal/fsck` | 只读完整性检查，CLI 与 API 共用 |
| `internal/arcset` | PG Store：arcset、relation、shard |
| `internal/dataset` / `internal/db` | 打开 dataset SQLite，读取 file/segment/shard |
| `cmd/cli/fs` | cobra 参数、信号处理、输出；业务调用 `fsops` / `fsck` |
| `cmd/webui/handler` | 本地挂载列表、fsck；不托管长时间阻塞的 mount |

## 4. 挂载对象与命令

```sh
# dataset：指定包含 *.db 的工作目录，或显式指定 SQLite
packfs fs mount --source-root=/data/datasets --mount-point=/mnt/pk
packfs fs mount --dataset-db=/data/datasets/<uid>.db --mount-point=/mnt/pk
packfs fs mount --source-root=/data/datasets --dataset-uid=<uid> --mount-point=/mnt/pk

# arcset
packfs fs mount --arcset-id=1 --dataset-db-dir=/data/datasets --mount-point=/mnt/pk

# 其他
packfs fs list [--json]
packfs fs umount --mount-point=/mnt/pk
packfs fs fsck --dataset-db=/data/datasets/<uid>.db [--checksum] [--json]
packfs fs fsck --arcset-id=1 [--dataset-db-dir=...] [--checksum] [--ec] [--json]
```

### 4.1 dataset 挂载

- `--source-root` 和 `--dataset-db` 二选一；`--source-root` 与 `--arcset-id` 互斥。
- `--source-root` 下恰好一个 dataset SQLite 时直接使用；支持扁平 `<uid>.db`、固定目录 `<dataset_key>/dataset.db`，以及直接指向 dataset 目录。多个时必须指定 `--dataset-uid` 或 `--dataset-db`。
- `--dataset-uid` 用于在 `--source-root` 下定位 `<uid>.db` 或 `<dataset_key>/dataset.db`。
- shard 路径按 `location.ResolveDataset` 解析：构建期 SQLite 副本优先；定稿后按规范路径回退（`shard_root` 或 `<dataset_dir>/shard/` → arcset 布局 → 对象存储根），必要时使用 PG 临时副本；本地默认 `<dataset_dir>/shard/`。
- 前置条件：
  1. SQLite 中只有一个 dataset；
  2. `status=built`；
  3. dataset SQLite 可读；当前按 `shard_root + logical_path` 解析 shard，`open` 时再检查文件；
  4. `format` / `compress` 合法且属于 FUSE 支持范围。
- 本地读取不要求 PG；仅当本地/规范副本不可用且需要 arcset 回退时才尝试 PG；挂载不写数据库。
- 当前 shard 文件缺失时挂载仍可列出元数据，`open` 返回 `ENOENT`。

### 4.2 arcset 挂载

- 必须指定 `--arcset-id`，并且 PG 可用。
- `--dataset-db-dir` 可选：指定后按 relation 的 `dataset_uid` 查找 `<dir>/<uid>.db` 或 `<dir>/<dataset_key>/dataset.db`；未指定时使用 PG 的 `t_dataset_ref.sqlite_path`。
- 索引根目录为 `<dataset_key>/`，文件路径为 `/<dataset_key>/<file_path>`。
- 不要求 arcset `status=completed`；DB 有记录即可列目录，物理 shard 缺失时读取返回 `ENOENT`。
- EC/PAD 不进入文件索引。
- arcset 当前目录由 PG `current_path`（或 metadata `default_root`）解析，必须是绝对路径；固定目录 create 会写入 `$STORE_ROOT/arcsets/<arcset_key>`。

### 4.3 挂载点与只读性

- 挂载点必须是绝对路径；目录不存在时创建，存在时要求为空目录。
- 文件权限 `0444`，目录权限 `0555`。
- 拒绝 `O_WRONLY` / `O_RDWR` 打开，返回 `EROFS`。
- 同一挂载点重复 mount 由 OS 挂载表拒绝。

## 5. 索引与读取

### 5.1 索引模型

```go
type SegmentLoc struct {
    ShardPath  string // 绝对路径
    Offset     int64  // shard 文件内偏移
    Size       int64  // 原始数据长度
    Csize      int64  // segment 压缩后长度；0 表示未按 segment 压缩
    FileOffset int64  // 文件内偏移，用于跨 shard 拼接
}

type Index struct {
    Files    map[string][]SegmentLoc
    Format   string
    Compress string
}
```

dataset 查询：

```sql
SELECT f.file_path, f.file_size,
       s.logical_path, seg.offset, seg.size, seg.csize, seg.file_offset
FROM t_file f
JOIN t_segment seg ON seg.file = f.id
JOIN t_shard s ON s.id = seg.shard
WHERE f.dataset = ?
ORDER BY f.file_path, seg.file_offset, seg.id
```

arcset 查询在 dataset 查询基础上增加 `s.seq`，用 `(dataset_ref, seq)` 映射到 PG DATA shard 的 `logical_path`。

规则：

- 虚拟路径只允许相对路径；拒绝空路径、绝对路径和 `..` 越界。
- 空文件保留长度为 0 的 segment。
- 同一文件跨多个 shard 时按 `file_offset` 排序；旧数据 `file_offset=0` 时按 `seg.id` 兜底。
- `t_file.file_size` 是文件大小权威值；segment `Size` 之和应一致，不一致记录警告。
- EC/PAD 不进入文件索引。

### 5.2 读取

`Open`：

- 检查所有 segment 的 shard 是否存在；缺失返回 `ENOENT`。
- 非 shard 级压缩时检查 `offset + size/csize` 不超出 shard 文件大小；越界返回 `EIO`。
- 拒绝写打开。

`Read`：

- 按 `file_offset` 顺序返回字节。
- 无压缩：`ReadAt`。
- `segment:zstd/xz`：读取 `csize` 后解压。
- `zstd/xz`：读取并解压整个 shard，再按 `offset + start` 截取。
- shard 缺失 → `ENOENT`；解压 / IO 失败 → `EIO`。
- 首版不做 fd 缓存和 decompressed cache。

### 5.3 shard 写入约束

- `bin`：允许同一文件拆成多个 segment、跨多个 shard；`shard pack` 必须按源文件 `Offset` 读取，并把 `file_offset` 写入 `t_segment`。
- `tar`：同一文件不拆分，一个文件整体进入一个 shard；打包结果超过 `shard_max_bytes` 时 pack/import 直接拒绝。
- `iso`：现有代码保留，不删除；不纳入新功能，FUSE 不支持挂载。
- `shard pack` 对 tar/iso 的多 segment 定义直接报错。
- 未实现压缩（如 `zstd_seekable`）在 `dataset create` / `shard pack` 入口直接报错。

### 5.4 百 GB 级随机读与压缩路径（后续实现）

> 当前状态：仍按 5.2 的旧实现；本节是目标设计，不属于 P0.5，不随本次 `unpack/copy` 实现。

#### 5.4.1 原则

- FUSE 是随机读，不能套 `shardio` 的 8 MiB 顺序 chunk pipeline。
- 随机读以 `ReaderAt` / `RangeReader` 为核心；单次 read 的内存由 FUSE 请求大小和显式缓存预算决定，不能按整个 shard 或整个 segment 分配。
- 顺序拷贝（挂载后 `cp`/`rsync`）仍由内核发起大量 FUSE read；通过 fd 缓存、readahead 和合理的 read size 优化，不能假设一次 read 就是 8 MiB。
- 当前 `internal/fuse/fuse.go` 的 `Read` 路径保持只读语义；缺 shard 返回 `ENOENT`，解压失败返回 `EIO`。

#### 5.4.2 未压缩 bin

- 保留 `ReadAt`，不引入顺序 pipeline。
- 增加有界 fd 缓存：按 shard 路径缓存打开的文件；建议按挂载实例限制数量，文件 release 或淘汰时关闭。
- 每次 read 使用有界 buffer pool；初始候选 64–256 KiB，按 FUSE 请求和实测调整；不使用 8 MiB 作为随机读 buffer。
- 顺序拷贝优先依赖内核 readahead；后续可评估显式 readahead 或增大 FUSE read size，但不在第一版引入。
- 不允许为了满足一次 read 而读取整个 shard。

#### 5.4.3 segment 压缩

- 小 segment：允许“整 segment 解压 + 有界缓存”；缓存 key 使用 shard 路径、offset、csize（必要时加 size/mtime），按挂载实例设置总缓存预算和 LRU 淘汰。
- 大 segment：zstd/xz 不支持任意 seek；随机读如果每次都从 segment 头解压到目标位置，成本可能接近整段解压。超过阈值时，优先走有界缓存或临时解压文件；没有预算时返回明确错误，不静默按整段分配。
- 顺序读取：可以流式解压，不要求缓存整个 segment。
- segment 大小阈值、缓存预算和淘汰策略必须可配置，初始值由 FUSE 基准实测确定；不要在代码中写死 100 GB 级别的默认值。

#### 5.4.4 shard 级压缩

- 当前 `os.ReadFile` + 全量解压只适用于小 shard；100 GB 级 shard 禁止走该路径。
- 目标默认策略：对超过阈值的 shard 级压缩 shard，`Open`/`Read` 返回明确错误（如 `EOPNOTSUPP`），提示改用未压缩或 segment 压缩。
- 可选策略：在显式启用时，将解压结果落到独立 cache 目录的临时文件，按 shard 加锁、设置磁盘预算和清理规则；不使用 tmpfs。
- 持久化解压缓存、`zstd seekable` 等作为后续独立设计，不与随机 `ReadAt` 混在一起。
- 不允许在每次 `Read` 时重新读取并解压整个 shard。

#### 5.4.5 挂载后拷贝

- 顺序拷贝的性能主要取决于 FUSE read size、fd 缓存、内核 readahead 和压缩解压成本。
- 随机读多的工作负载优先 fd 缓存和小请求 buffer；顺序拷贝优先 readahead 和较大的有效请求。
- 多实例部署时，fd 缓存、segment 缓存和临时解压文件的预算按挂载实例叠加，必须有上限。

#### 5.4.6 观测与验收

需要记录：

- 读请求次数、字节数、平均/最大 read size；
- fd 缓存命中/未命中、open 次数；
- segment 缓存命中/未命中、缓存字节数、淘汰次数；
- 解压字节数、解压耗时、峰值 RSS；
- 顺序拷贝和随机读的吞吐、延迟。

验收至少包括：

- 100 GB 未压缩 bin 随机读不产生整 shard 分配；
- 大 segment 压缩随机读不产生无界 `make([]byte, csize)`；
- 100 GB shard 级压缩默认拒绝，不出现整 shard `os.ReadFile`；
- 顺序拷贝和随机读的缓存预算可观测、可限制。

待定问题：segment 缓存阈值、总缓存预算、shard 级压缩是否提供临时解压文件、是否引入 `zstd seekable`。

## 6. 格式与压缩支持矩阵

| 格式 / 压缩 | FUSE 挂载 | 读取方式 | 说明 |
|---|---|---|---|
| `bin` + 无压缩 | 支持 | 直接 `ReadAt` | 推荐 |
| `bin` + `segment:zstd/xz` | 支持 | 按 segment 解压 | 推荐；随机读好 |
| `bin` + `zstd/xz` | 支持但警告 | 每次读取全量解压 shard | 不适合 100GB 级 |
| `tar` + 上述压缩 | 支持 | 按 payload offset 读取 | 文件不跨 shard |
| `iso` | 不支持 | 不适用 | 现有代码保留；`shard unpack` 仍可用 |
| `zstd_seekable` | 不支持 | 不适用 | 创建 / 打包入口拒绝 |

> 上表描述当前实现。5.4 的目标设计会把超过阈值的 shard 级压缩改为默认拒绝，不再允许每次读全量解压 100 GB shard。

## 7. 挂载生命周期

mount 是进程级轻量操作；**不写数据库挂载记录**。OS 挂载表是权威状态。

1. 解析目标、检查挂载点、打开 dataset SQLite 或 PG。
2. 构建索引并检查前置条件；失败则不 mount。
3. 调用 FUSE mount。
4. 阻塞运行；收到 SIGINT/SIGTERM 后卸载，进程退出即结束。

卸载：

1. 解析绝对挂载点。
2. 从 OS 挂载表确认该挂载点属于 packfs；否则拒绝。
3. 依次尝试 `fusermount3 -u`、`fusermount -u`、`umount`。
4. 失败返回错误；成功结束。

列表：

- `fs list` 读取本机 OS 挂载表，只显示 packfs 挂载。
- FUSE `FsName` 使用 `packfs:dataset:<uid>` / `packfs:arcset:<id>`，用于从 OS 挂载表恢复目标类型和标识。
- `--json` 输出数组；不把“记录存在”误报为“已挂载”。

多节点：首版不增加 `host` / `pid` 字段，假设挂载只在本机可见；跨节点挂载管理不在 packfs 范围。

## 8. fsck

只读检查，不修改 `status` / `health` / `last_check`。

### 8.1 dataset

```sh
packfs fs fsck --dataset-db=/data/datasets/<uid>.db [--checksum] [--json]
```

检查：

- SQLite 可打开，且只有一个 dataset。
- `status=built`。
- 每个 `t_shard` 文件存在，磁盘大小与 `t_shard.file_size` 一致。
- 每个 segment 的 `offset` / `size` / `csize` / `file_offset` 非负；非 shard 级压缩时范围不越界。
- 同一文件的 segment 在 `file_offset` 上连续、`Size` 之和等于 `t_file.file_size`。
- `--checksum`：校验 shard BLAKE3 checksum；文件级 BLAKE3 checksum 作为后续扩展。

### 8.2 arcset

```sh
packfs fs fsck --arcset-id=1 [--dataset-db-dir=...] [--checksum] [--ec] [--json]
```

检查：

- PG 可访问；arcset / relation / shard 可读。
- 每个 relation 的 dataset SQLite 可打开，`dataset_uid` 一致；`--dataset-db-dir` 可覆盖 PG 的 `sqlite_path`。
- 每个 DATA/EC/PAD 文件存在，磁盘大小与 `t_shard.file_size` 一致。
- PG DATA shard 的 `(dataset_ref, seq)` 能在对应 dataset SQLite 中找到。
- stripe 完整：`DATA + PAD = k`、`EC = m`；`m=0` 时最后一条带允许不足 k。
- `--checksum`：校验每个 shard BLAKE3 checksum。
- `--ec`：校验 EC 的 BLAKE3 checksum，以及 PAD 的存在性和大小=0；不做 RS 校验（见 [validate.md](validate.md)）。

### 8.3 输出

报告字段：

- `target`：`dataset:<uid>` 或 `arcset:<id>`。
- `shards`：dataset 为 DATA shard 数；arcset 为 PG 中 DATA/EC/PAD shard 总数。
- `files`：dataset 为本 dataset 的 `t_file` 行数；arcset 为所有关联 dataset 的 `t_file` 行数之和。
- `issues`：问题列表，无问题时为 `[]`；`ok` 表示整体是否通过。

输出行为：

- 文本模式输出 target、shards/files 数量、issues 数量和明细。
- `--json` 输出上述结构化报告。
- 有缺失、大小不符、checksum 不符、stripe 不完整时退出码非 0。
- 单个文件不可读不中断检查；最后汇总。

## 9. API 与 WebUI

### 9.1 API

| 方法 | 路由 | 说明 |
|------|------|------|
| GET | `/api/fs/mounts` | 本机 OS 挂载表中的 packfs 挂载 |
| POST | `/api/fs/fsck` | 同步执行只读检查；请求指定 dataset_uid 或 arcset_id |

- 不提供 HTTP mount / umount：挂载阻塞、需要本机 FUSE 权限和进程托管。
- 不提供 `DELETE /api/fs/mounts`；挂载记录已废弃，卸载只通过 CLI 的 `fs umount`。
- 挂载列表来自 WebUI 服务所在节点的 OS；跨节点不可见；容器内只显示容器命名空间。

### 9.2 WebUI

增加“文件系统”页签：

- 展示本机 packfs 挂载：挂载点、类型、dataset UID / arcset ID。
- 对 dataset / arcset 执行 fsck，展示结构化结果。
- 不显示挂载/卸载按钮，避免通过 Web 触发本机挂载权限操作。

## 10. 已确认决策

| 编号 | 决策 |
|------|------|
| C1 | ISO 不纳入新功能；现有代码保留；`fs mount` 不支持 ISO |
| C2 | shard 级压缩允许挂载，但输出警告；不适合 100GB 级 |
| C3 | 不提供 HTTP mount/umount；API 只做挂载列表和 fsck；WebUI 不触发挂载 |
| C4 | 旧 dataset 的 tar/iso 数据不保证 FUSE；需要时重新生成 shard |
| C5 | dataset 挂载不要求 PG；仅在本地/SQLite 副本不可用且已注册时尝试 PG 回退 |
| C6 | arcset 挂载不要求 `completed`；DB 有记录即可列目录 |
| C7 | dataset 挂载要求 `status=built` |
| C8 | fsck 只读，不修改状态 |
| C9 | 不增加 host/pid；挂载只在本机可见 |
| C10 | shard 缺失时 `Open` 返回 `ENOENT` |
| D1 | tar/iso 单文件超过 `shard_max_bytes` 时 pack/import 直接拒绝 |
| D2 | dataset 和 arcset 都不写数据库挂载记录；`t_fs_mount` 废弃 |
| D3 | dataset 挂载与全量 `shard unpack` 均按 `location.ResolveDataset` 解析（构建期副本 → 全局规范路径 → 对象规范路径 → PG/NEED_STAGE） |
| D4 | `--dataset-db-dir` 仅在显式指定时覆盖 PG 的 `sqlite_path` |

## 11. 实施顺序

1. **shard 写入与解包**：源文件定位、`file_offset`、tar payload offset、格式拆分限制、bin 跨 shard unpack 拼接。
2. **FUSE 读取**：索引排序、`MountOptions`、`Open` 检查、路径与压缩校验、tar 支持、ISO 拒绝。
3. **fsops**：dataset 源目录发现、arcset `--dataset-db-dir`、OS 挂载表、卸载。
4. **fsck**：dataset / arcset 只读检查、checksum、ec、JSON。
5. **API / WebUI**：本地挂载列表、fsck、WebUI 文件系统页签。
6. **验收**：单元测试、Linux 真实 FUSE mount、`examples/astro` 冒烟、全量测试。

## 12. 验收标准

- bin 大文件跨 shard 写入、FUSE 读取、`shard unpack` 三方内容一致。
- tar 单 shard 文件 FUSE 读取正确；ISO 挂载被明确拒绝。
- dataset mount 不依赖 PG，不写数据库；arcset mount 支持 `--dataset-db-dir`。
- `fs list` / `fs umount` 基于 OS 挂载表；非 packfs 挂载点拒绝卸载。
- `fs fsck` 能发现缺失 shard、大小不符、checksum 不符、stripe 不完整；不修改状态。
- Linux FUSE3 环境已完成真实挂载、读取、写拒绝、卸载验收；macFUSE 环境作为本地开发兼容项，不作为阻塞条件。
- `go test ./...`、`go vet ./...` 通过；`examples/astro` 全流程通过。
