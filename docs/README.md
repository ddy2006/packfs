# packfs 文档

> 顶层文档地图。各目录的 `README.md` 是入口；同一主题只保留一个权威文档，其他文档链接，不重复内容。

| 目录/文档 | 内容 |
|-----------|------|
| [design/README.md](design/README.md) | 系统架构与设计索引、实现状态、权威来源 |
| [design/overview.md](design/overview.md) | 系统概览、领域模型、核心流程 |
| [data-plane/README.md](data-plane/README.md) | 数据面 I/O、性能、执行模型与基准 |
| [design/glossary.md](design/glossary.md) | 术语 |
| [../build/README.md](../build/README.md) | 构建、PostgreSQL 容器与 schema |
| [../README.md](../README.md) | 项目入口、构建与使用 |

## 分层

- **design/**：系统“是什么”。领域模型、存储 schema、命令语义、arcset 生命周期、placement、EC 编解码、FUSE、WebUI。
- **data-plane/**：数据“怎么流、怎么快、怎么适配硬件”。本地/网络 I/O、操作模型、执行策略、profile、基准测试。

## 维护约定

- 新增专题文档时，先判断它属于 `design/` 还是 `data-plane/`，并在对应 `README.md` 登记。
- 设计文档不写大段实测数据；实测方法、矩阵和结果放 `data-plane/benchmark.md` 或 `data-plane/ec-benchmark.md`。
- 修改文档路径时同步更新所有引用；提交前用 `rg` 检查旧路径是否清零。
