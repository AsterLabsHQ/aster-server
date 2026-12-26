# aster-server 开发约定

- 仓内导入以 [go.mod](go.mod) 的 `github.com/AsterLabsHQ/aster-server` 为前缀，同步 [tools.mod](tools.mod)，不用 `.local`。保持 `ones`、`ONES_*` 和对外契约兼容，不提交凭据。
- 改业务先查[领域地图](docs/arch/context-map.md)确定归属。按 DDD 分层，依赖方向为 `server → service → biz` 和 `data → biz`。用例定义仓储接口，Wire 注入实现。
- [文件名](CONTRIBUTING.md#file-naming)尽量短，每份源码的全部测试只放在同目录的一个同名 `_test.go` 文件里，已有就追加，不另加场景名或编号。

## 按任务查阅和验证

动手前打开对应章节，涉及多项就逐项核对。表中列出局部检查，命令默认在仓库根目录执行。Linux 和 macOS 的文档、契约与回归脚本需要 PowerShell 7（`pwsh`）。

| 任务 | 动手前读什么 | 如何验证 |
| --- | --- | --- |
| 补测试 | 按上面的命名规则查找已有测试。跨包夹具放 [test/testworld](test/testworld)。 | 在被测包目录运行 `go test -mod=readonly .`。 |
| 只改文档 | 读所改小节并核对引用的路径和命令。 | 检查标题锚点，运行 `make docs-check` 和 `git diff --check`。 |
| 改用例、读写、事件或后台任务 | 读[交互通道](docs/arch/context-map.md#三条交互通道)中的对应行，按[统一术语](docs/arch/ubiquitous-language.md)命名。跨域写必须调用所属域命令。 | 用包测试覆盖成功、拒绝和失败路径。 |
| 新增包或调整依赖 | 查[分层与依赖方向](docs/arch/architecture-guard.md#分层与依赖方向)和[包检查器](tools/archguard/packages.go)，只登记必要的单向依赖。 | `make check-arch` |
| 改写入归属或表结构 | 查[SQL 所有权](docs/arch/architecture-guard.md#sql-所有权)及受影响的表。 | `make check-arch`，改结构再按该节检查基线。 |
| 改入口、构造函数、Wire 或日志 | 读[入口与装配](docs/arch/architecture-guard.md#入口与装配)。各命令独立注入，不手改生成文件。 | 跑相关包测试。装配变更跑 `make wire check-wire` 并提交生成文件。CLI 变更跑 `make check-contracts`。 |
| 改服务、配置或发现 | 查[服务配置](docs/services.md#服务调用与配置)或[后端发现模式](docs/services.md#后端发现模式)。新增配置同步[样例](configs/server.env.example)，仅 `internal/infra/discovery` 接入 Nacos 和 `k8s.io`。 | 按[服务验证](docs/services.md#验证)运行相关 Go 测试。 |
| 改 API 或内部 RPC | 读[契约升级](docs/arch/proto-contracts.md#升级与检查)。Proto 和补注归 aster-proto，协议代码只在该仓生成。生产代码仅在 `service`、`server` 直接导入锁定的生成包，不用客户端 SDK。 | `make check-proto`，按[导出流程](docs/arch/proto-contracts.md#仅导出-openapi-文档)复验 OpenAPI，获批后才更新。 |
| 改 HTTP、路由或权限 | 读[服务入口与契约](docs/arch/architecture-guard.md#服务入口与契约)。路由或权限变化时同步权限文档和网关投影。 | `make check-contracts` 检查服务分区和双网关隔离。 |
| 改 OCI 契约制品 | 读[文件格式](docs/arch/contract-artifact.md#文件格式)。 | `go test -mod=readonly ./tools/contractpack` |
| 改基建、部署或媒体节点 | 按下表找实现，读[应用基建与部署](docs/arch/architecture-guard.md#应用基建与部署)中的对应项。 | 按该项在本仓验证。跨仓行为变更同步验收场景。 |

| 范围 | 维护入口 | 约定 |
| --- | --- | --- |
| 契约发布 | [HTTP、权限与事件的 OCI 制品](docs/arch/contract-artifact.md) | 制品格式、差异报告和消费方校验流程在此维护 |
| 应用基建 | [数据库](internal/data/db) · [文件存储](docs/attachment-storage.md) · [媒体处理](docs/media-processing.md) · [数据保留](docs/retention-inventory.md) · [Kafka 消息代理](internal/data/kafkaevents/providers.go) · [投递队列](cmd/internal/cli/delivery.go) · [任务运行器](pkg/jobrunner) · [可观测性](pkg/telemetry) · [组织单点登录](docs/services.md#组织单点登录) · [邮件](docs/services.md#邮件) · [智能体工具](internal/service/agenttools/handler.go) | 新接入的组件在本行补充适配器、配置和验证文档 |
| 部署与验收 | [默认 Compose](compose.yaml) · [启动和迁移](docs/compose.md) · [Helm 部署](docs/kubernetes.md) · [容器构建](deploy/docker/backend.Dockerfile) · [网关来源](deploy/docker/gateway-source.sh) · [初始化](deploy/all/) | 本仓独立构建、启动和自测。跨仓验收和外部运维由 `aster-infra` 维护 |

架构决策与依赖规则写入架构门禁。新领域在地图登记职责、接口、交互及专属规范。新增架构、领域或基建规范时在对应任务行补充引用。

分支、提交与评审遵循[贡献指南](CONTRIBUTING.md#branch--pr-discipline)。提交前按[检查清单](CONTRIBUTING.md#local-pre-pr-checklist)执行，完整 PostgreSQL 17 回归用 `make test-all`。
