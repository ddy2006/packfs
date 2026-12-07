# PostgreSQL migrations

- 文件名格式：`000N_<name>.sql`；版本号必须唯一且递增。
- `packfs db migrate` 按版本顺序执行未应用的迁移，并在 `schema_migrations` 记录版本。
- 每个文件在独立事务中执行；不要在里面写 `BEGIN` / `COMMIT`。
- `0001_initial.sql` 与 `build/postgres/arcset_schema.sql` 的 v1 baseline 对应；后续变更只新增迁移文件，不修改已发布的迁移。
