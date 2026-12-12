# PostgreSQL migrations

- 文件名格式：`000N_<name>.sql`；版本号必须唯一且递增。
- `packfs db migrate` 按版本顺序执行未应用的迁移，并在 `schema_migrations` 记录版本。
- 每个文件在独立事务中执行；不要在里面写 `BEGIN` / `COMMIT`。
- `0001_initial.sql` 与 `build/postgres/arcset_schema.sql` 的 v1 baseline 对应。
- **发布前例外**：当前 packfs 尚未生产发布；2026-12 的 checksum/BLAKE3 变更直接修改 baseline 和 `0001_initial.sql`，不新增迁移。已有开发库必须重建；生产发布后恢复“只新增迁移、不修改已发布迁移”的规则。
