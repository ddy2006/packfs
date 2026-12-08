# Docker 镜像全流程（examples/astro）

只依赖 Docker，用 `packfs/astro` 镜像执行完整流程。原始数据预先生成在宿主机可见目录，容器只读挂载；输出写另一个可见目录。宿主机不需要 Go。

| 项目 | 数量 |
|---|---:|
| 原始文件 | 1920 |
| DATA shard | 48 |
| stripe | 12 |
| EC shard | 24 |
| 总 shard | 72 |

镜像内的 `full-pipeline.sh` 先运行应用 planner 生成 `plan.tsv`，再用 `dataset create --plan-file` 创建 dataset，随后 pack/import。

## 0. 目录约定

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export OUT="$ASTRO_DATA/docker"

mkdir -p "$OUT"
```

## 1. 生成原始数据

```sh
DATA_ROOT="$RAW" bash "$REPO/examples/astro/simulate.sh" \
  "$REPO/examples/astro/dataset.def"

find "$RAW/dat/1177938016" -type f | wc -l
# 1920
```

每个文件只覆盖 1 秒：

```text
1177938016/1177938016_1177940019_ch133.dat
```

原始数据留在 `$RAW/dat`，后续三种运行方式共用。

## 2. 构建镜像

```sh
make -C examples/astro build
docker image inspect packfs/astro:latest >/dev/null
```

`make` 先构建 `packfs/cli:latest`，再构建 `packfs/astro:latest`。只改文档或脚本后需要重新构建，容器才会使用新脚本。

## 3. PostgreSQL

dataset-only 可跳过本节。arcset、EC、recover 需要 PostgreSQL。

```sh
docker rm -f packfs-pg-astro-docker >/dev/null 2>&1 || true
docker run -d --name packfs-pg-astro-docker \
  -e POSTGRES_DB=packfs \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_PASSWORD=changeme \
  -p 55434:5432 \
  postgres:18.3 >/dev/null

until docker exec packfs-pg-astro-docker psql -U packfs -d packfs -c 'select 1' >/dev/null 2>&1; do
  sleep 1
done

docker exec -i packfs-pg-astro-docker psql -U packfs -d packfs \
  < "$REPO/build/postgres/arcset_schema.sql"
```

已有 PostgreSQL 时不要重复导入 schema；旧库先执行 `packfs db migrate`。

## 4. 运行完整流程

```sh
docker run --rm \
  --add-host=host.docker.internal:host-gateway \
  -v "$RAW:/raw:ro" \
  -v "$OUT:/work" \
  -e SOURCE_ROOT=/raw \
  -e DATA_ROOT=/work/data \
  -e SKIP_SIMULATE=1 \
  -e PACKFS_PG_URL='postgres://packfs:changeme@host.docker.internal:55434/packfs?sslmode=disable' \
  packfs/astro:latest bash full-pipeline.sh --with-ec
```

关键点：

- `SOURCE_ROOT=/raw` 是只读原始数据，脚本不会删除。
- `DATA_ROOT=/work/data` 是容器内输出目录，对应宿主机 `$OUT/data`；每次运行会清理重建。
- `SKIP_SIMULATE=1` 表示复用已生成的数据。
- 容器里的 PostgreSQL 地址必须用 `host.docker.internal`，不能用 `127.0.0.1`。

仅跑 dataset（不需要 PostgreSQL）：

```sh
docker run --rm \
  -v "$RAW:/raw:ro" \
  -v "$OUT:/work" \
  -e SOURCE_ROOT=/raw \
  -e DATA_ROOT=/work/data \
  -e SKIP_SIMULATE=1 \
  packfs/astro:latest bash full-pipeline.sh
```

## 5. 预期结果

脚本最后输出：

```text
files: 1920
shards: 48
ec: 4+2
time: ...s
VERIFY: OK
```

宿主机产物：

```text
$RAW/dat/1177938016/                                   # 原始数据，仍为 1920 个
$OUT/data/db/dataset.db
$OUT/data/shard/1177940019_1177940058_ch133.tar.zst    # 48 个逻辑 shard
$OUT/data/unpack/                                      # 1920 个文件
$OUT/data/arcset/arcset.json
$OUT/data/arcset/<partition>/...                       # DATA/EC 文件
```

EC 流程还会执行一次恢复演练：删除一个 DATA 副本，`stripe recover`，重新生成 EC，再 validate、complete、export。因此最终 `$OUT/data/shard/` 只有 47 个物理文件，恢复的那个副本在 `$OUT/data/arcset/<partition>/` 下；逻辑 DATA shard 仍是 48 个。

## 6. 清理

```sh
docker rm -f packfs-pg-astro-docker >/dev/null 2>&1 || true
rm -rf "$OUT"
# $RAW 保留
```

删除镜像（可选）：

```sh
make -C examples/astro clean
```

## 常见错误

- `PACKFS_PG_URL` 连接失败：容器内不能用 `127.0.0.1` 指向宿主机；确认使用 `host.docker.internal`，Linux 需要 `--add-host`。
- `relation "t_arcset" does not exist`：PostgreSQL 没有导入 schema；新库导入 `build/postgres/arcset_schema.sql`，旧库执行 `packfs db migrate`。
- `SOURCE_ROOT` 下找不到 `1177938016`：先用第 1 节命令生成数据，或检查 `$RAW/dat`。
- `plan file references unknown file`：plan.tsv 的 `file_path` 与 dataset 扫描出的相对路径不一致。
- `plan does not cover file`：有源文件没有出现在 plan.tsv 中。
- `permission denied`：`/raw` 是只读挂载，脚本只读取；确认输出目录 `$OUT` 可写。
- 修改脚本后行为没变：镜像里是构建时复制的脚本，重新执行 `make -C examples/astro build`。
- 构建卡在 `apt-get`：构建阶段需要访问 Debian 镜像安装 `python3` 和 `libdigest-sha-perl`；网络受限时先给 Docker 配置代理或可用镜像源。
- macOS 文件共享限制：确保仓库目录在 Docker Desktop 的可共享路径内。
