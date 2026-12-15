# aster-server 开发约定

改动前先从[领域地图](docs/arch/context-map.md)确定业务事实归谁，再按职责选层。新增用例遵循 DDD，顶层目录参考 [Kratos Layout](https://github.com/go-kratos/kratos-layout)。分支、提交与评审遵循 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 架构分层

模块名与仓库地址一致。以 [go.mod](go.mod) 的 `github.com/AsterLabsHQ/aster-server` 作为仓内 import 前缀，[tools.mod](tools.mod) 同步。不要引入 `.local` 占位路径。保留现有 `ones` 命令、`ONES_*` 环境变量和对外契约的兼容性。

主依赖方向为 `server → service → biz` 和 `data → biz`。运行时用例通过自己定义的接口调用仓储，由 Wire 注入具体实现。

| 位置 | 应放入的内容 | 边界 |
| --- | --- | --- |
| [api](api) | [Proto 导入与检查](docs/arch/proto-contracts.md)、[OpenAPI](api/openapi.yaml)、事件和权限契约 | Proto 与补注由 aster-proto 维护，直接导入锁定的公开 Go 模块，禁止本地再生成协议代码 |
| [internal/server](internal/server) | Kratos 应用、路由、中间件、生命周期、[工作进程协调](internal/server/worker) | 依赖业务接口，不写领域规则或 SQL |
| [internal/service](internal/service) | 按领域解码、转换调用主体、调用用例、映射响应与错误 | 不直接依赖具体仓储 |
| [internal/biz](internal/biz) | 按限界上下文组织模型、不变量、用例、仓储接口 | 不依赖 HTTP、Kratos、数据库驱动或具体存储 |
| [internal/data](internal/data) | 仓储实现、事务、锁、迁移和外部客户端 | 根包只提供共享技术资源，[服务装配包](internal/data/assembly)按入口绑定仓储、查询与同事务协作者，SQL 由负责该数据的子包执行 |
| [internal/infra/discovery](internal/infra/discovery) | Kratos 注册与发现、提供方适配及连接池 | SDK、认证选项和注册键只在此包使用 |
| [internal/conf](internal/conf) | 各进程的配置加载、校验和脱敏 | 新增配置同步[配置样例](configs/server.env.example)，不提交真实凭据 |

新增包和同层依赖先核对[架构门禁](docs/arch/architecture-guard.md)与[包依赖检查](tools/archguard/packages.go)。只登记实际需要的单向依赖。测试跟随被测包，跨包夹具放 [test/testworld](test/testworld)，通用工具放 [tools](tools)。

## 领域开发

- 先用[统一术语](docs/arch/ubiquitous-language.md)命名，在 `biz/<领域>` 定义业务规则与最小接口。HTTP、CLI、工作进程复用同一用例。历史数据适配器中的业务编排逐步归入用例。
- **同步写入**遵循[命令一致性表](docs/arch/command-consistency.md)和[表写入归属](docs/arch/table-ownership.yaml)。跨域写调用所属领域的命令，事务内协作接口放 [data/tx](internal/data/tx)。不要跨域直接改表。明确权限、锁序、回滚范围及业务、审计、发件箱的原子性。
- **只读查询**在 [biz/query](internal/biz/query) 声明读取接口，由 [data/query](internal/data/query) 实现投影。先按主体、租户与授权范围裁剪，再排序、分页或聚合。
- **异步事件**参照[事件契约](api/events.md)、[锁序与消费水位](docs/arch/lock-and-cursor-map.md)和[后台任务契约](docs/arch/background-jobs.md)。明确事件顺序、幂等键、租约和失败恢复位置。

可按计划发布用例追踪一次改动，从 [HTTP 适配](internal/service/planning/record_plan_draft.go) 到[业务用例](internal/biz/planning/scheduling_usecase.go)、[事务实现](internal/data/planning/scheduling.go)和[内存替身测试](internal/biz/planning/scheduling_usecase_test.go)。

## 入口、Wire 与日志

- 独立 HTTP 进程的职责、配置和作业归属见[独立服务与双网关](docs/services.md)。在[路由声明](internal/server/authorization_http_routes.go)指定唯一服务归属，在各自的 [Wire 注入器](cmd/project/wire.go)选择依赖集。修改路由或权限后运行 `go generate ./internal/server`，提交权限文档，按[网关版本更新](docs/services.md#网关版本更新)同步公开授权投影和[目录摘要](api/gateway.sha256)，并通过双网关隔离与服务分区检查。
- `cmd` 下每个可执行包在本目录维护 `main.go`、`wire.go` 和 Wire 生成的 `wire_gen.go`，入口调用本包注入器。原 [cmd/server](cmd/server) 只保留 `main.go`、`wire.go`、`wire_gen.go`。[main](cmd/server/main.go) 只调用注入器、运行命令并返回退出码。参数解析和命令调度放 [cmd/internal/cli](cmd/internal/cli)，应用生命周期放 [server.NewApp](internal/server/app.go)。
- 各层用 `wire.NewSet` 将本层构造函数组织为 `ProviderSet`。[data](internal/data/data.go) 提供共享技术资源，[装配包](internal/data/assembly)用 `wire.Bind` 绑定仓储接口，[biz](internal/biz/biz.go)、[service](internal/service/service.go)、[server](internal/server/providers.go) 分别提供用例、适配器和服务。[应用注入器](cmd/server/wire.go) 只用 `wire.Build` 组合依赖集，独立命令由 [CLI 注入器](cmd/internal/cli/wire.go) 按需装配。不要在入口手工创建仓储或工作进程。
- 构造函数显式接收依赖，资源初始化返回对应清理函数。同一命令复用[数据库连接池和事务管理器](internal/data/resources.go)。停止工作进程后再释放资源，启动失败也要清理。
- [进程日志](cmd/internal/process/process.go)与 [CLI 日志 Provider](cmd/internal/cli/log.go) 统一使用 `github.com/go-kratos/kratos/v3/log`。Kratos v3 的 `log.NewLogger` 包装 JSON handler，返回 `*slog.Logger`。CLI 在解析配置前调用 `log.SetDefault`，HTTP 和 `kratos.Logger` 共用该实例。保留请求上下文、链路字段与敏感字段过滤，避免各层自行初始化日志器。

## 基建与后续引用

| 范围 | 现有依据 | 后续规范的引用位置 |
| --- | --- | --- |
| 架构 | [分层与 SQL 规则](docs/arch/architecture-guard.md) · [入口约束](tools/archguard/packages_test.go) | 新的依赖规则或架构决策补到架构门禁文档并在本行引用 |
| 领域 | [上下文地图](docs/arch/context-map.md) · [命令一致性](docs/arch/command-consistency.md) | 新领域在地图登记职责、接口与交互方式，专属规范从对应领域链接 |
| 服务发现 | [注册适配器](internal/infra/discovery/registry.go) · [身份 RPC](https://github.com/AsterLabsHQ/aster-proto/blob/786ddb0102ff4e5691079e4a6227975e8e3b6e6e/business/support/identity/v1/identity.proto) · [运行与验证](docs/services.md) | 内部契约变更运行 `make check-proto`，检查[依赖边界](docs/arch/architecture-guard.md) |
| 契约发布 | [HTTP、权限与事件的 OCI 制品](docs/arch/contract-artifact.md) | 制品格式、差异报告和消费方校验流程在此维护 |
| 应用基建 | [数据库](internal/data/db) · [文件存储](docs/attachment-storage.md) · [媒体处理](docs/media-processing.md) · [数据保留](docs/retention-inventory.md) · [Kafka 消息代理](internal/data/kafkaevents/providers.go) · [投递队列](cmd/internal/cli/delivery.go) · [任务运行器](pkg/jobrunner) · [可观测性](pkg/telemetry) | 新接入的组件在本行补充适配器、配置和验证文档 |
| 部署与验收 | [默认 Compose](compose.yaml) · [启动和迁移](docs/compose.md) · [容器构建](deploy/docker/backend.Dockerfile) · [网关来源](deploy/docker/gateway-source.sh) · [初始化](deploy/all/) | 本仓独立构建、启动和自测。跨仓验收和外部运维由 `aster-infra` 维护 |
| 专用媒体节点 | [启动器模块](deploy/media/launcher/go.mod) · [部署说明](docs/media-processing.md) · [隔离验收](scripts/media-test/ci.sh) | 独立的 Linux 服务与测试共用本仓启动器源码，保持与业务进程的权限边界 |

## 按改动验证

从本仓根目录运行。Wire 使用 Go 模块锁定的工具版本。Linux 和 macOS 上执行文档、契约与回归检查需要 PowerShell 7（`pwsh`）。

- 修改 Compose、镜像或初始化逻辑时执行 `bash deploy/all/check.sh`，在单仓隔离环境验证冷启动和保卷重建。修改媒体启动器时执行 `go -C deploy/media/launcher test ./...`，在一次性 Linux 节点运行隔离验收。
- 修改构造函数、接口绑定或注入器后执行 `make wire` 和 `make check-wire`，一并提交受影响的生成文件，不手改 `wire_gen.go`。
- 修改领域规则时补齐成功、拒绝与失败路径测试。修改依赖或写入归属时运行 `make check-arch`。涉及数据库结构时加跑 `make check-schema` 和 `go run -mod=readonly ./cmd/archmap -check`。
- 修改 API 后运行 `make check-proto`。按[文档导出流程](docs/arch/proto-contracts.md)用 `make check-openapi` 复验投影，只有批准后的文档更新才执行 `make openapi`。修改路由或权限后运行 `go generate ./internal/server`。HTTP、权限或 CLI 变更运行 `make check-contracts`。涉及跨仓行为时同步验收场景。
- 文档引用用 `make docs-check` 验证。提交前按[贡献指南](CONTRIBUTING.md)执行检查，完整 PostgreSQL 17 回归用 `make test-all`。
