# 架构门禁

在后端 Go 模块目录执行以下命令。此命令也是 `make check-arch` 的接入入口。

```sh
go test -mod=readonly -count=1 ./tools/archguard
```

## 分层与依赖方向

[进程壳](../../cmd/internal/process/service.go)通过回调接入 Wire，和 [Worker](../../internal/server/worker/server.go)、业务服务共享[生命周期状态](../../internal/server/lifecycle/state.go)。`TestGatewayDependencies` 同时检查进程壳的传递依赖，禁止引入 data、jobrunner 和 pgx。项目入口的子进程测试单独允许构造 jobrunner 测试队列。

`aster-server` 采用 [Kratos Layout](https://github.com/go-kratos/kratos-layout) 的顶层结构。`internal` 下面按职责分层，`biz`、`service` 和 `data` 内部再按限界上下文划分。依赖方向由 [包检查器](../../tools/archguard/packages.go) 的 `TestArchitecture` 验证。

| 目录 | 职责和依赖边界 |
| --- | --- |
| [internal/biz](../../internal/biz) | 定义模型、不变量、业务用例和仓储接口。业务包仅依赖登记过的业务包，禁止依赖 HTTP、Kratos、数据库驱动和存储客户端。 |
| [internal/data](../../internal/data) | 实现 `biz` 定义的接口，持有事务、锁和外部客户端。`data/query` 下为只读投影，`data/tx` 定义只能在事务内使用的协作接口。根包只提供共享技术资源，[服务装配包](../../internal/data/assembly)按入口绑定仓储、查询与同事务协作者。 |
| [internal/service](../../internal/service) | 解析请求、转换主体、调用业务接口、映射响应和错误。禁止引用具体的数据实现。 |
| [internal/infra/discovery](../../internal/infra/discovery) | 服务注册、订阅、实例过滤与连接回收。仓内只依赖 `conf`，禁止 SQL。Nacos SDK、`k8s.io`、发现凭据、认证选项、注册键和协议后缀仅在该包处理。 |
| [internal/server](../../internal/server) | 创建 Kratos HTTP 和内部 gRPC 服务并注册路由、中间件和凭据检查。通过接口接收已构造的业务能力，负责生命周期与[工作进程协调](../../internal/server/worker)，不写领域规则或 SQL。 |
| [pkg/tlsidentity](../../pkg/tlsidentity) | 按 `pkg` 层规则供 `server` 和 `data` 复用，负责[证书热加载与连接跟踪](../services.md#后端证书热加载与换根)。禁止 SQL 和对 `internal` 的反向依赖。gRPC 凭据适配留在 `internal/server`。 |
| [internal/conf](../../internal/conf) | 从环境变量加载、校验并脱敏各进程的配置。配置样例放在 [configs](../../configs/server.env.example)。 |

各层在本包的 `ProviderSet` 中声明构造函数。[data](../../internal/data/data.go) 提供共享资源，[装配包](../../internal/data/assembly)通过 `wire.Bind` 将仓储实现绑定到业务接口，[biz](../../internal/biz/biz.go) 提供用例，[service](../../internal/service/service.go) 提供调用方适配器，[server](../../internal/server/providers.go) 提供 HTTP 服务。[cmd/server/wire.go](../../cmd/server/wire.go) 通过 `wire.Build` 组装 Kratos 应用。[命令行注入入口](../../cmd/internal/cli/wire.go) 选择进程资源、独立工作进程和运维命令需要的依赖。

`internal/data/assembly/<服务>` 按当前承载路由的进程分组。`identity` 绑定身份、智能体和开放平台，`project` 绑定定义、自动化和通知，`workitem` 绑定工作项、评审、跨空间、查询和导入导出，`insights` 绑定视图、搜索和分析查询，`planning` 绑定排期和日历。仅计划入口和 `ones serve` 注入平台日历授权。工作项入口和独立工作进程不注入此回调。`ones serve` 组合这些依赖集，节点完成任务只由内嵌和独立工作进程装配。仅 [CLI 的消息中继入口](../../cmd/internal/cli/wire.go)选用 [`kafkaevents.ProviderSet`](../../internal/data/kafkaevents/providers.go)，独立 HTTP 服务不引入 Kafka 客户端。修改依赖后执行 `make wire`，将受影响的 `wire_gen.go` 一并纳入版本控制。`make check-wire` 和 `make check-arch` 都会检查生成文件是否与声明一致。

[成员仓储](../../internal/data/assembly/identity/membership/membership.go)按入口选择。身份服务、`ones serve` 和独立工作进程保留租户成员停用回调。分析、计划、工作项、项目和 CLI 的 `wireIdentity` 使用轻量实例。租户停用只撤销投票、会签并清理角色默认绑定，单独发送会签撤销通知。[项目成员移除](../../internal/data/assembly/project/member_cleanup.go)还要清理指派、角色和节点执行人，保留 agent 运行通知、关注通知和跨空间同步。

撤销节点确认、工作项预设、共享视图、指标和关联视图设置的项目事件只写审计与发件箱。它们均不匹配 [agent 事件](../../internal/biz/projectevents/agent.go)、[关注通知](../../internal/data/workitem/follower_notifications.go)、[提及和评审通知](../../internal/data/workitem/event_notifications.go)、[导入通知](../../internal/data/importexport/event_notifications.go)或[跨空间事件](../../internal/data/crossspace/event_hooks.go)的消费条件。新增事件时应核对这些条件，再选择发布路径。

工作项预设由工作项域维护，成员离开后仍保留预设及创建者标识。配置发布移除类型时，[项目服务](../../internal/data/definition/config_persistence.go)在项目锁内调用[工作项清理命令](../../internal/data/workitem/record_writers_definition.go)，防止复用类型 ID 时恢复旧预设。清理与发布同事务回滚，项目账号对 `record_presets` 的读取和删除按 [C2](service-boundaries.yaml) 登记。分库时改用带版本的类型移除事件，撤销跨服务授权。启用预设前应先升级所有配置发布入口。

计划使用[跨空间事件生产钩子](../../internal/data/assembly/events/crossspace.go)，保留评审门禁、授权快照及同步入队。项目发布配置时另需字段绑定和流程迁移。计划草稿移除节点执行人仍由工作项撤销会签并清除载荷（L1 §5 C3）。计划交付物和项目样本没有跨空间字段值或关联视图输入。初始链接和消费任务仅在工作项、工作进程和 `ones serve` 的[完整装配](../../internal/data/assembly/workitem/pipeline)中提供。计划与工作项共用[排期仓储](../../internal/data/assembly/planning/scheduling)。

[项目自动化](../../internal/data/assembly/project/automation.go)在 HTTP 入口只允许试算动作，执行规则由工作进程负责。项目样本直接分阶段创建工作项，自动化试算只校验创建参数，两者均不应用任务模板，项目入口不注入创建用例的模板和待处理日期规则回调。

[投递队列](../../cmd/internal/cli/delivery.go)、[媒体队列](../../cmd/internal/cli/media.go)及[初始化命令](../../cmd/internal/cli/schema_commands.go)由 CLI 独立装配。禁止在 `cmd/internal/cli` 中新增跨服务的业务事务编排。跨域用例和事务协作者由业务层和受门禁检查的装配包维护。[测试夹具](../../test/testworld/datafixture)不进入生产导入图。

### 入口与装配

Wire 使用 [Go 模块](../../go.mod)锁定的工具版本。[分层说明](#分层与依赖方向)中的装配依赖变更包括修改构造函数、接口绑定或注入器。各层用 `wire.NewSet` 组织依赖，应用注入器只用 `wire.Build` 组合依赖集。不要在入口手工创建仓储或工作进程。

[入口检查](../../tools/archguard/packages_test.go)中的 `TestServerEntryPointLayout` 通过 `go list` 发现 `cmd` 下所有可执行包。每个可执行包在本目录维护 `main.go`、`wire.go` 和 Wire 生成的 `wire_gen.go`，入口调用本包注入器。[cmd/server](../../cmd/server) 只保留这三个文件，[main](../../cmd/server/main.go) 只调用注入器、运行命令并返回退出码。[CLI](../../cmd/internal/cli) 解析参数和调度命令，[server.NewApp](../../internal/server/app.go) 管理应用生命周期。

构造函数显式接收依赖，资源初始化返回清理函数，启动失败也要清理。同一命令的各个组件共用[数据库连接池和事务管理器](../../internal/data/resources.go)。[Kratos 应用](../../internal/server/app.go) 在租户检查通过后按配置启动内嵌工作进程。Kratos 停机钩子与 Wire 生成的清理函数共用一次关闭操作，确保工作进程退出后再关闭数据库。

[进程日志](../../cmd/internal/process/process.go)与 [CLI 日志](../../cmd/internal/cli/log.go) 统一使用 `github.com/go-kratos/kratos/v3/log`。用 `log.NewLogger` 包装 JSON 处理器，返回 `*slog.Logger`。[CLI](../../cmd/internal/cli/run.go) 解析配置前调用 `log.SetDefault`，HTTP 中间件和 `kratos.Logger` 共用该实例。保留请求上下文、链路字段和敏感字段过滤，避免各层自行初始化日志器。

### 用例与包依赖

迁移由数据层管理，SQL 由负责该表的数据子包执行。[data/query](../../internal/data/query) 实现 [biz/query](../../internal/biz/query) 声明的只读投影，跨域事务通过 [data/tx](../../internal/data/tx) 中的接口协作。

在 `internal/biz/<领域>` 定义业务规则和最小接口。HTTP、CLI 和工作进程复用同一用例，历史数据适配器中的业务编排逐步移入用例。新增用例参照[开发步骤](../../CONTRIBUTING.md#adding-a-use-case)。

以计划发布为例，[HTTP 适配器](../../internal/service/planning/record_plan_draft.go) 解码请求，[业务用例](../../internal/biz/planning/scheduling_usecase.go) 决定预览复核、应用变更、建立基线和发出事件的顺序。[PostgreSQL 适配器](../../internal/data/planning/scheduling.go) 锁定草稿并在同一事务内执行回调。任意一步失败都会回滚。业务测试可以用 [内存替身](../../internal/biz/planning/scheduling_usecase_test.go) 验证执行顺序。

`TestArchitecture` 通过 `go list -json` 检查生产包与测试包，限定同层包之间可用的依赖。测试夹具和集成测试可使用单独登记的依赖。退役路径 `internal/store` 保持删除，禁止直接或传递引用。`internal`、`cmd`、`api`、`pkg`、`test` 和 `tools` 保持在同一个 Go 模块内。检查遵循当前 `GOOS`、`GOARCH`、CGO 和默认构建标签。

测试跟随被测包，跨包夹具放 [test/testworld](../../test/testworld)。通用工具放 [tools](../../tools)，压测参数在 [tools/bench](../../tools/bench/command.go) 中解析。

[通用故障诊断](../../pkg/telemetry/diagnostics.go)在一次有界遍历中收集错误类型和分类。只有 `internal/server` 根包、`cmd/internal/cli`、`internal/data/eventbus` 和 `pkg/jobrunner` 可以传入 [PostgreSQL 标识符提取器](../../pkg/telemetry/pglog)。网关、共享 HTTP 过滤器和进程入口只依赖通用诊断，避免把数据库驱动带入网关。

### 服务入口与契约

独立 HTTP 进程按[服务职责](../services.md#独立服务与双网关)和[作业归属](../services.md#服务调用与配置)选择各自的 [Wire 依赖集](../../cmd/project/wire.go)，共用进程日志与观测。新增独立入口需在[包检查器](../../tools/archguard/packages.go)登记。领域服务按[服务依赖集](../../internal/server/providers.go)装配所需端口。

兼容入口与服务入口共用[路由声明](../../internal/server/authorization_http_routes.go)。按[路由与凭据](../services.md#路由与凭据)指定唯一服务归属，由[路由分区测试](../../internal/server/gateway_test.go)与 OpenAPI 测试核对。改路由或权限后运行 `go generate ./internal/server` 并提交权限文档，按[网关版本更新](../services.md#网关版本更新)同步公开授权投影和[目录摘要](../../api/gateway.sha256)。

网关及其传递依赖白名单位于独立模块。主仓 `TestGatewayDependencies` 拒绝重新引入网关目录、代理和 v2 依赖。`make check-gateways` 校验公开归档、路由摘要、Wire、依赖白名单和双侧逐路由隔离。

[发现适配器](../../internal/infra/discovery/registry.go)实现 Kratos `registry.Registrar` 和 `registry.Discovery`。应用、网关和 Wire 仅使用通用发现接口、稳定服务名和协议。[包门禁](../../tools/archguard/packages.go)拒绝其他生产包直接导入注册中心 SDK 或其专用适配器。验证命令见[服务说明](../services.md#验证)。

[五域 HTTP 契约](proto-contracts.md)生成的消息在传输适配层与业务对象之间转换，[包门禁](../../tools/archguard/packages.go)将 aster-proto 生产依赖限制在 service 与 server 层，并排除客户端聚合包。[导入检查](../../tools/archguard/proto_test.go)拒绝重复协议代码和生成工具。同步认证的 [Protobuf](https://github.com/AsterLabsHQ/aster-proto/blob/1910d5649a99df325e4bd0e577c587607400c1f6/business/support/identity/v1/identity.proto) 属于内部传输契约，禁止业务包引入 gRPC。内部契约变更运行 `make check-proto` 和 `make check-arch`。

[api](../../api) 保留 [OpenAPI](../../api/openapi.yaml)、[事件](../../api/events.md)和[权限](../../api/permissions.md)契约。[错误码](../../api/errors.json)从源码生成，列出每个 `code` 的 HTTP 状态和固定文案；状态为空的只出现在预览等回答内部。新增或修改错误后运行 `go run -mod=readonly ./cmd/archmap -errors`。错误码须为常量，否则守卫失败。[文档命令](../../cmd/openapi)仅从 `internal/service/protohttp` 引入注册依赖，避免依赖已有的嵌入文档。按[导出流程](proto-contracts.md#仅导出-openapi-文档)用 `make check-openapi` 复验投影，只有批准后的文档更新才能运行 `make openapi`。

### 应用基建与部署

- 修改数据库、消息投递、任务运行器或可观测性时，查对应实现并运行相关包测试。存储和媒体按[附件契约测试](../attachment-storage.md#契约测试)、[媒体验收](../media-processing.md#验收)或[数据保留回归](../retention-inventory.md#回归验证)选择检查。
- 修改 Compose、镜像、网关来源或初始化逻辑时，读[构建与校验](../compose.md#构建与校验)及[迁移说明](../compose.md#停机保留卷和迁移)。执行 `bash deploy/all/check.sh`，在单仓隔离环境验证冷启动和保卷重建。
- 修改 [Helm Chart](../../deploy/helm/aster-server) 或后端的端口、探针、账号、证书和配置时，读[部署说明](../kubernetes.md)，执行 `bash deploy/helm/check.sh`。
- 专用 Linux 媒体节点和测试共用本仓[启动器模块](../../deploy/media/launcher/go.mod)，保持与业务进程的权限边界。修改启动器前读[部署说明](../media-processing.md#上线顺序)，执行 `go -C deploy/media/launcher test ./...`，再在一次性 Linux 节点运行[隔离验收](../../scripts/media-test/ci.sh)。

## SQL 所有权

修改依赖或表写入归属后运行 `make check-arch`。涉及数据库结构时加跑 `make check-schema` 和 `go run -mod=readonly ./cmd/archmap -check`，验证结构与冻结清单。

第二道检查读取 [冻结表归属登记](table-ownership-frozen.yaml) 与 [活跃写路径迁移登记](active-write-paths.yaml)，从当前工作树重新解析 `internal/data/schema` 的 PostgreSQL 基线、该包的引导写路径和领域维护写路径。它同时核对 [当前表归属](table-ownership.yaml) 和冻结登记允许的变动，包括 15 个已迁出的 Tier C 触发器。Tier A、Tier B 的定义与原有副作用逐项核对。维护写路径由表所有者对应的受管包执行。Schema 包的基线与演示 SQL 从固定文件嵌入。运行时探针仅查询经标识符转义的 `runtime_schema_status` 视图。受管生产代码按 Go 类型识别 `database/sql` 和 pgx 执行入口，检查写入目标、已登记函数的传递写入及 `CopyFrom` 的目标表。

门禁可以解析 Go 常量、由已知片段拼接的语句，以及初始化后未重新赋值或取地址的局部变量。登记的 `authzsql` 构造器可进入 `WHERE`、`ON`、`HAVING`、`WHEN` 或布尔运算符后的谓词位置。解析时检验片段保留为独立词法单元，引号、注释、表名等位置会被拒绝。无法解析的运行期语句、驱动预编译名、批次执行和表名会在调用行报错。数据库运行角色继续控制部署时的真实写权限。

生产 Go 代码统一通过 `db.WithSavepoint` 操作保存点，仅 `internal/data/db` 可直接使用 `SAVEPOINT`、`ROLLBACK TO` 和 `RELEASE SAVEPOINT` 语句。

负向自测通过临时 Go 模块把低层包直接依赖高层包，以及把新域模块的写语句指向其他域的表，分别调用门禁并断言具体错误。相关正向用例覆盖经登记的组装依赖和域内写入。

跨空间授权快照由 [snapshot](../../internal/data/crossspace/snapshot/authorization.go) 在调用方事务内捕获。该适配器只允许执行登记的 `capture_cross_space_event_authorizations` 语句，[负向测试](../../tools/archguard/writes_test.go) 覆盖额外写入和其他语句。

## 服务边界与耦合基线

[服务边界登记](service-boundaries.yaml)按一服务一库的目标维护。已部署服务登记可执行入口。计划中的服务通过 `split_from` 指定当前承载接口的已部署服务，并至少拥有一个领域、一张表或一项任务。文件上传和下载入口在 `workitem`，文件与媒体表从 `platform` 逐表划给 `asset`。跨空间和导入导出仍归 `workitem`，列为候选服务。网关不持有业务表。

`TestServiceBoundaries` 从工作树重新解析[应用表及写入领域](table-ownership.yaml)。业务表按领域归属，`platform` 和 `eventkit` 逐表登记，迁移账本不计入应用表。`space_event_outbox` 只服务于 `space_audit_events`，归 `project`。同一张表不能登记两个业务归属。

`per_service_infra` 逐表标记由各服务在自己的库中维护的基础设施，覆盖领域归属。例如 `idempotency_keys` 是本地收据表，计划服务创建工时时，收据与工时、发件箱同事务提交。业务事件日志、消息发件箱、中继、收件和位移表按基础设施统计。

`jobs` 登记调度方。`job_writers` 只能补充 `jobs` 中已有的任务，写入方必须是已登记且与调度方不同的服务。`cross_project_node_start` 由 `planning` 调度，`workflow_upgrade` 由 `project` 调度，节点启动和实例迁移都由 `workitem` 写入。

任务检查从生产包收集 [jobrunner](../../pkg/jobrunner) 的 `Queue` 字面量、`Periodic` 调用和[租约键](../../internal/data/jobs/store.go)的 `jobs.Key.Queue`，合并去重后核对漏登和多登。`agent_run` 直接通过租约认领。

**authzsql 与租约队列的封闭清单**

只接受下列写法。无法确定关系名或队列名、超出清单的构造一律报错。

| 范围 | 可识别的写法 |
| --- | --- |
| [授权模板](../../tools/archguard/service_authz.go) | 合并 `+`、括号、字符串类型间转换、`fmt.Sprintf`（`%s`、`%v`、索引、`%%`，显式传入并用完实参）和 `strings.Join`（无索引的切片字面量、常量分隔符），只检查最外层。其他容器元素、函数实参、`Value.text` 和独立赋值各自检查。 |
| 模板来源 | 字面量、常量、局部赋值与追加、显式或命名返回、本包直接调用和方法表达式。`if`、`switch` 合并可继续执行的分支，未赋值路径保留原值。闭包改写或取址使变量不再可信。索引等未知值限明确的操作数位置，含括号包裹的谓词。 |
| 标量与关系 | [受检标量](../../internal/data/authzsql/references.go)可用于比较或 `TRIM` 等函数。跳过空表名候选。关系限迁移中的表、视图和函数，包内可静态组装的 CTE，同一模板的别名，以及 `jsonb_array_elements`、`jsonb_array_elements_text`、`unnest`。嵌套查询照常检查。 |
| 诊断文本 | 仅跳过内建 `panic`、`errors.New`、`fmt.Errorf`、标准库 `log` 输出和 slog、Kratos 日志的消息参数，不含结构化字段。从普通读点反向追踪，未取址且仅用于诊断的变量可跳过初始化、分支赋值和自引用。 |
| [队列构造](../../tools/archguard/service_jobs.go) | `Queue.Name`、`Key.Queue` 只能在构造时写入非空常量或未改写、未取址的稠密常量列表遍历值。值转换须源自受检字面量。逐处检查直接调用的 `Periodic` 第一参、`scanAutomationJob` 第三参。 |
| [取址和写入](../../tools/archguard/service_jobs_sources.go) | `jobs.Key`、`jobrunner.Queue`、`files.task` 按布局匹配，忽略标签。禁止队列字段改写或取址、涉及这些布局的指针转换（预声明 `nil` 除外）。禁止对布局或经指针、结构体、数组、切片、map 递归包含它们的值取址或 `new`，含泛型实例化和指针接收者隐式取址。 |
| 取址例外 | 允许普通字段取址。租约限列明的 `jobs.Lease` 句柄操作、`media.task.lease` 私有指针和 `lockAttempt` 的返回对象、`controlAttempt` 交给回调的副本。隐式取址限列明的 `files.task`、`agent.attemptLock` 方法。 |
| 零值与传递 | 允许全零值、分支初始化、拷贝、结构体字段和函数透传。`Claim`、`ClaimTx`、`SettleTx`、`Start`、`RunQueues` 只拒绝直接传入的全零键或队列字面量。变量中的空队列由[租约存储](../../internal/data/jobs/store.go#L137)在认领时拒绝。 |
| [文件任务](../../internal/data/files/worker.go) | 仅 `task.jobKey` 可用接收者的 `queue`。仅允许 `QueryRowContext(...).Scan(...)` 第五参 `&t.queue`，核对接收者及[候选查询](../../tools/archmap/sql_file_queues.go)第五列的 `CASE` 常量。 |

**残余边界**　扫描器不追踪队列值到执行点。对已返回的租约句柄再次解码、反射改写嵌套字段、循环后写并在下一轮读取需人工核对。

新增队列须在[服务边界登记](service-boundaries.yaml)的 `jobs` 中指定调度方。[分类门禁](../../tools/archguard/service_boundaries.go) 要求 `job_kinds` 对每项任务恰好分类一次，只允许可观测积压、周期清理和仅记录执行三类。[TestBacklogServiceBoundaries](../../internal/server/worker/backlog_test.go) 双向核对积压队列与采集归属，当前无迁移例外。[TestBacklogServiceSQLReachability](../../tools/archguard/service_runtime_test.go) 用运行时授权的 SSA 可达性检查服务读取函数，防止接入积压采集时引入其他服务的表。改变取值方式时同步更新[队列夹具](../../tools/archguard/service_jobs_test.go)。

[耦合基线](service-coupling.yaml)由 [archmap](../../cmd/archmap/main.go) 生成，按目标服务计算，包含以下四类关系。此基线的生产包清单与类型检查固定使用 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`。独立的 `CheckArchitecture` 仍按当前构建目标检查。

- **外键**按约束记录两端服务、来源表与列、引用表与列、删除及更新动作。部分列执行 `SET NULL` 时，`delete_sets` 记录目标列。仅一端属于基础设施的单列在 `infra_foreign_keys`，两端同属基础设施或同一服务的略去。
- **SQL 读取**按生产包和其他服务的应用表去重。沿用写归属检查的执行点和表达式解析，计入 Go 中的固定引导语句，略去嵌入的迁移和演示脚本。
  - [词法扫描](../../tools/archmap/sql_reads.go)识别 `FROM`、`JOIN`、`DELETE ... USING`、括号连接、逗号分隔的来源、`ONLY`、`LATERAL`、`TABLE` 和 `COPY ... TO` 的源表，排除删除目标。`COPY ... FROM` 的表按写入目标检查，输入流或文件不计为表来源。运行时命令仍受原有白名单约束。扫描不解析名称作用域，与真实表同名的公用表表达式（CTE）可能误报。
  - 读取视图时，沿嵌套视图和视图调用的函数展开到底表，按底表归属记录，便于核对 `security_invoker` 视图所需的读权限。单服务视图也参与展开。运行时 SQL 直接调用的函数和写入触发的触发器不在此处展开。
  - 调用处保留谓词占位并从执行点回溯 `authzsql` 常量。包内按上方封闭清单独立检查各处字符串表达式，即使片段随后被覆盖或从未执行。若需在几张表中选择，按分支返回各自完整的静态 SQL。
  - 授权包 `authzread`、`authzsql` 和任务积压查询 `backlog` 各自列出。涉及 `per_service_infra` 的跨归属读取也保留，统计业务服务之间的读取时排除上述共享来源和基础设施表。
  - 运行时与迁移的服务读取统一支持 `表`、`schema.表` 和 `数据库.schema.表`。任意数据库名和 schema 均按末段匹配，双引号内的点保留。扫描不解析当前数据库或搜索路径，异库、异 schema 的同名表可能多报。写入归属检查仍按原有限定名规则执行。
- **二进制依赖**从每个已部署入口沿 `go list` 的生产导入关系递归遍历，只统计其他服务在 `internal/data` 下的实现包和查询包。`biz` 和 `service` 层的跨服务导入不在这项门禁范围内。共享设施、授权包、事务协作接口和测试依赖不计入。`assemblies` 在[服务边界登记](service-boundaries.yaml)中逐包记录承载入口。单服务装配包必须按同名已部署服务登记。跨服务导入时，装配包及其传递依赖分别按各自归属统计。共用装配在 `shared_assemblies` 逐包列出至少两个已部署的消费者，按同一生产导入图核对完整集合，多出或缺少入口均报错。共用装配没有单一服务归属，其传递依赖照常统计。两类装配互斥，均禁止执行 SQL。
  - 新增数据子包须能按[数据包路径](../../tools/archguard/service_boundaries.go)确定归属，共享包和 `tx/*` 接口包须显式列明。未分类的包即使没有 SQL 或未被入口引用也会报错。`tx/configmodel` 归 `workitem`，度量、全景和甘特图查询归 `insights`，工作项查询归 `workitem`。
- **同事务协作者与数据库对象**记录本地事务拆分前需要核对的装配和隐式依赖。静态引用只能说明存在协作路径，实际写入与事务范围仍需对照用例确认。
  - [同事务协作者](../../tools/archguard/service_collaborators.go)记在 `transaction_collaborators`。函数级扫描统一覆盖数据根包和登记的全部装配包，包括[项目事件包装器](../../internal/data/assembly/events/writer.go)、方法和包级辅助函数。项目事件的[业务实现](../../internal/data/projectevents)仍按包级导入汇总。
  - `assemblies` 用 `go/types` 从返回类型或返回表达式确定所属服务，按函数体中引用的数据实现、查询包、`tx/<领域>` 接口和实际使用的变量类型归集其他服务。跨装配包递归展开同一服务及无明确归属的具名辅助函数，遇到其他服务的构造函数只记该服务。包级函数变量（如 `var hidden = func() { ... }`）中的协作调用需人工核对。
  - 基线省略装配函数的包路径。所有扫描根之间，除 `init` 外的函数名必须唯一，方法按 `类型名.方法名` 判重。门禁按服务对逐次核对函数名，同名条目多出一次也会报告新增耦合。
  - 包级 Wire 声明扫描覆盖 `internal/data` 根包及其所有生产子包，包括实现包自行声明的 [`nodecomplete.ProviderSet`](../../internal/data/nodecomplete/providers.go) 和 `kafkaevents.ProviderSet`。`wire.NewSet` 直接注册数据子包构造函数时，按构造函数所在服务指向其参数中的 `tx/*` 接口所属服务记录。所有包共用一张去重表，同一构造函数在多个包中注册只计一次。
  - 包级声明中用 `wire.Bind(new(I), new(*T))` 绑定跨服务接口时，按接口所在服务（消费方）指向具体类型所在服务（实现方）记录。除 `per_service_infra` 和共享接口包 `biz/workflow`、`biz/eventbus` 外，两端都必须能确定所属服务。装配时自定义的包装类型也须满足这一要求。每个绑定在 `assemblies` 中用绑定表达式作函数名。消费方、实现方和绑定表达式都相同的声明跨包只计一次。例如 [SpacePermissionGroupMutations 绑定](../../internal/data/assembly/identity/membership/membership.go)记为 `project → identity`。
  - 无法确定唯一归属的多服务函数及共享组装包单列在 `composition`，例如 `authorizeAutomationMetricDigest` 和 `internal/data/projectevents`。`direct_imports` 按生产包路径对记录领域实现之间的跨服务直接导入，排除已按函数扫描的装配包、查询包和事务接口。`files`、`filestore`、`media` 归 `asset`，`webhook` 归 `openplatform`。
  - [数据库对象](../../tools/archmap/service_objects.go)记在 `database_objects`。服务基线对视图和函数使用与运行时读取相同的词法扫描，沿视图引用和函数调用展开读写表，同名重载合并。表写入归属清单保留原有读表口径。触发器按执行函数分组，合并挂载表及函数读写表。只列涉及至少两个业务服务的对象，基础设施表保留在表清单中，不计入服务数。

若授权 SQL 或租约队列必须保留特殊构造方式，在 PR 中说明调用点、允许的表或队列全集及约束依据。在[授权模板检查](../../tools/archguard/service_authz.go)或[队列检查](../../tools/archguard/service_jobs.go)中登记范围明确的例外，同时补齐可识别来源和拒绝未知来源的测试，随登记一起评审。单独更新队列清单或耦合基线无法放行未知来源。

评审按**只减不增**执行。减少耦合时重新生成清单，随改动一起提交。新增关系即使被其他删减抵消，门禁仍逐项报告。确需增加时，在 PR 中逐项说明原因和后续消除办法，经评审确认后更新基线。不要手改生成文件。

```sh
go run -mod=readonly ./cmd/archmap
go run -mod=readonly ./cmd/archmap -check
make check-arch
```

## 服务数据库授权

`ones relay-messages` 使用独立账号 `aster_relay_runtime`。[授权扫描](../../tools/archguard/service_runtime.go)从 `MessageRelayQueue` 的实现方法和 `EventBacklogSnapshot` 追踪 SQL。中继读取 `message_outbox`，领取并更新 `message_relay_queue`，只读 `message_quarantine` 以统计暂停分区。`aster_runtime` 无隔离消息读取权限。

共享库内，[迭代报告](../../internal/data/query/workitem/burndown.go)允许 `aster_workitem_runtime` 对 `insights` 的 `metric_work_item_status_spans` 和 `metric_status_span_progress` 执行普通 `SELECT`。仅在请求日趋势时读取，按租户、项目和已授权的工作项限定时段与待处理事件。这样可以复用[流程效率](../../internal/data/query/metrics/flow.go)的回填和水位，在同一只读快照内核对范围和状态。由 `archmap` 根据 SQL 生成读取清单，先部署授权再启用查询。分库时改用 `insights` 按可见工作项批量提供时段和水位，撤销这两项授权。

同一 PostgreSQL 17 数据库、同一业务 schema 内，每个已部署入口使用 `aster_<服务名>_runtime`。[授权清单](../../internal/data/schema/service_grants.sql)是可执行的视图定义，供迁移、[授权脚本](../../deploy/postgres/provision-runtime.sql)和[启动自检](../../internal/data/schema/runtime_status.sql)共用。[逐表例外](service-db-exceptions.md)按账号列出写入和锁定读取，并分别统计。两份文件由上面的 `archmap` 命令一次生成，禁止手改。

[入口扫描](../../tools/archguard/service_runtime.go)复用 `binary_dependencies` 的生产包图、Linux 构建目标和写归属检查的 SQL 执行点。共享包还含其他入口和 CLI 的方法。扫描从各入口的 `main` 和初始化函数沿 Go SSA 追踪直接调用、函数值、闭包、已注入接口和方法调用，包含授权谓词及实际使用的基础设施。生成结果是静态上界。已绑定但未调用的回调、同名同签名接口的其他实现、可达函数内不可达的闭包和条件分支可能多计，反射调用或将 `any` 重新断言为新接口需要另行核查。装配变化后须复核清单差异。

[SQL 展开](../../tools/archmap/sql_expand.go)沿嵌套视图、函数调用、写操作触发的触发器（含 `WHEN` 条件）和索引表达式递归计算。当前重载按同名函数合并依赖，清单按参数类型逐一登记。触发器函数本身无需直接授权，调用方仍需要其函数体所用的表和函数权限。服务路径（含 `authzsql` 片段）显式调用 `nextval`、`setval`、`currval`、`lastval` 或通过 `FROM` 读取未登记的序列时生成失败，须先人工登记序列和所需权限并扩展授权模型。普通 IDENTITY 插入不受影响。继续拒绝 `SECURITY DEFINER`。只读视图和状态视图只授 SELECT，服务账号无账本访问权。

| 标记 | 权限含义 |
| --- | --- |
| `s` | SELECT。跨服务普通读取只授此项。 |
| `i u d` | 分别表示 INSERT、UPDATE、DELETE。自有表按写策略开放，其他表按操作生成，普通追加不自动授 SELECT，读取目标、返回列、推断冲突索引或指定冲突约束时授 SELECT。UPSERT 计入 UPDATE。只追加表不授 DELETE，`event_outbox` 只允许更新 `cross_space_authorizations_captured`。 |
| `l` | `FOR SHARE` 等行锁，按查询层次及 `OF` 别名定位。[PostgreSQL 17 的 SELECT 权限要求](https://www.postgresql.org/docs/17/sql-select.html)规定，`FOR UPDATE`、`FOR NO KEY UPDATE`、`FOR SHARE` 和 `FOR KEY SHARE` 对每张被锁定的表至少需要一列 `UPDATE` 权限。没有普通 `UPDATE` 时只授登记列。 |
| `x` | 按函数签名授 EXECUTE。脚本撤回应用例程默认的 PUBLIC EXECUTE。 |

**锁列只在消除跨服务锁定读取前过渡使用。** [服务边界](service-boundaries.yaml)的 `db_lock_columns` 逐表登记 20 张表的 `runtime_lock`。PostgreSQL 的锁定读取需要至少一列的 UPDATE 权限。生成器只接受[单一基线](../../internal/data/schema/migrations/0001_baseline.sql)中直接声明的 `runtime_lock boolean CHECK (runtime_lock IS NULL)`，授权时再核对数据库目录。生成器和架构门禁均禁止在 `service_grants.sql` 中执行表结构 DDL。

B1b 收窄后，`insights` 在 `records` 上只保留读取和行锁。原整表 UPDATE 收窄为仅可更新 `runtime_lock`，单一基线的校验和随之改变。仅更新该列为 NULL 不改变业务字段。`users` 的更新触发器在资料未变时保留原时间和版本，其他时间戳和审计触发器按业务列触发。[真实行测试](../../internal/server/service_runtime_locks_integration_test.go)逐账号验证锁读、整行值、列权限和 CHECK。

先消除对目标表的跨服务锁定读取，再删除对应登记、重新生成清单并执行迁移与授权，确认已撤销最后一项专用列授权。随后用新的 Contract 迁移删除该列，保留已发布的基线原文。

**登记例外**。在[服务边界](service-boundaries.yaml)的 `db_exception_tasks` 下，按入口、`writes` 或 `locks`、目标归属标记默认清理任务。同一入口下的 `write_tables` 和 `lock_tables` 分别按表覆盖写入和锁定任务，未命中实际操作的登记会报错。编号只解释已有 SQL，不能直接授予任何权限。新增服务对缺少任务时生成失败，同一对新增表或操作也会由 `archmap -check` 逐项报告。移除权限同样需要重新生成。评审时逐表核对调用路径、同事务要求和退出条件，移除最后一个调用时同步删除任务登记。按目标服务统计，未拆出的 `split_from` 领域仍算跨服务。

| 任务 | 当前耦合与清理方向 |
| --- | --- |
| C1、C2、C3 | L1 §5 的成员停用级联、项目定义与工作项的编号、流程和跨空间字段绑定协作、工作项与排期双向写入。F 阶段解除。 |
| C4 | D1 阶段将附件配额改为预留、确认和释放。 |
| C5、C6、C7 | E 阶段将自动化和搜索投影、项目事件消费者、视图与通知等改为事件或领域命令。 |
| C8 | project 在[空间管理事务](../../internal/data/definition/space_user_groups.go)内调用 identity 维护权限组、成员与部门。F 阶段改由身份服务独立执行命令，解除三表写入。 |
| D5 | F 阶段处理跨空间事件授权捕获与复核，以及跨项目节点启动函数。启动作业同时经计划协作者写入，保留 C3。 |
| B1b | 装配收窄已完成，例外为零。剩余协作按 L1 §5 的条目跟踪。identity 的 `record_field_clocks` 是 C1 扫描上界，停用只更新 `records.revision`，触发器只监听插入或 `attributes` 更新。扫描按表和操作展开，保留生成授权。 |
| B2-H | 目前由 identity 承载 agent、openplatform，由 project 承载 automation、notification。拆出入口后移除。 |
| B2-L1、B2-L2、B2-L3 | 分别跟踪账号、授权与通知状态锁，文件与配额锁，以及项目、记录、团队与跨空间范围锁。用对应服务的校验、预留或版本检查替代后撤权。 |

### B3 账本与授权兼容

[执行器](../../internal/data/schema/migrate)仅支持 PostgreSQL 17。共享库先全量部署 B3-1a 读端，再运行 `ones migrate`。首次升级要求 #111 最终基线的 LF SHA-256 为 `f44273ef255ec9ae2519d64a2f817d42d36b14689dc618f1195fb148c12431ef`，并复核 20 个锁列。旧表切换主键、执行 [0002](../../internal/data/schema/migrations/0002_runtime_grant_state.sql)、回填已授权角色及更新视图在同一事务提交。旧版单行执行器将拒绝新账本。禁止重写旧卷摘要或回退账本。

- **锁与历史**。迁移全程在同一专属连接持有会话锁 `49464612282`。外部 DDL 也必须遵守此协议，在同一连接先执行 `SELECT pg_advisory_lock(49464612282)`，完成核查及全部 DDL 后再执行 `SELECT pg_advisory_unlock(49464612282)`。否则索引可能在身份核查与按名操作之间被替换。迁移前核对全部历史及两份清单的角色并集，库中任一角色缺少本地登记、版本领先、同版本摘要或下限不同、兼容下限后退时停止。
- **事务边界**。仅冷建的 `0001`、`0002` 与初始视图，或 B2 账本升级、`0002` 与初始视图合并提交。B2 初始化提交前，按 #111 冻结清单复算旧服务视图和已回填角色的对象、权限与锁列摘要。只有冷建允许空回填。若链止于此，同一事务发布最终清单并运行种子钩子。若还有后续文件，初始视图只反映已生效权限，事务文件逐份提交 DDL 与账本行。整条链成功后才在一个事务中发布最终 desired 并运行一次种子钩子，末尾为并发索引时也一样。每次提交前独立核查 PUBLIC 以及运行账号对账本及 active 的表级和列级权限，发现任何权限即回滚该事务。新函数在迁移中撤销 PUBLIC EXECUTE。
- **脚本门禁**。仅 [schema/migrate](../../internal/data/schema/migrate/ledger.go) 可维护账本。迁移脚本禁止改写或清空账本，新增过程体禁止引用账本或执行动态 SQL。[archmap](../../tools/archmap/sql_inventory.go) 与执行器共用[文件头解析](../../internal/data/schema/migrate/header.go)。保留冻结基线的只读状态视图及按摘要固定的 `0002` 例外。
- **过程体引用**。新增迁移中的 `DO`、`CREATE [OR REPLACE] FUNCTION` 和 `CREATE [OR REPLACE] PROCEDURE` 必须使用单个 `$$...$$` 或 `$tag$...$tag$` 包裹过程体。普通单引号、`E'...'`、`U&'...'` 和分段字符串均会被拒绝。函数清单和迁移门禁[共用解析逻辑](../../tools/archmap/sql_objects.go)，保留冻结基线 `0001_baseline.sql` 中已有的 `BEGIN ATOMIC` 定义。静态 `REVOKE EXECUTE` 和触发器的 `EXECUTE FUNCTION` 可以使用。
- **发布授权**。[期望清单](../../internal/data/schema/desired.sql)从生成清单和共享账号的冻结对象列表投影。新增表须在 `shared_added` 中登记，并注明从共享账号的哪个版本起授权。任一账号的清单有变化，都须在[角色版本](../../internal/data/schema/grants.go)中升一版，否则已安装的库会拒绝迁移。`migrate` 后逐角色执行 [provision-runtime.sql](../../deploy/postgres/provision-runtime.sql)，同键事务锁内按 desired 生成 ACL，替换该角色的 active 后逐对象复核。中断时重跑授权，其他已提交角色无需回退。运行账号不能直接读写账本或 active。
- **登记**。[写路径登记](active-write-paths.yaml)中的 `sql_sha256` 对按序迁移逐份拼接仓内路径、冒号、LF 规范化后的字节数、冒号与原文后求 SHA-256。`desired_sha256` 单独登记期望视图的 LF 摘要。修改[状态视图](../../internal/data/schema/runtime_status.sql)后用 `go run ./cmd/archmap` 更新 `runtime_status_sha256` 与生成清单。

- **账本**。B2 校验唯一基线的名称与摘要。B3 对已应用迁移逐项核对程序已知前缀的版本、文件名与摘要，允许数据库领先。全部行（含 `applying`）的 `min_compatible_version` 最大值高于程序版本时拒启，提示“Please upgrade the binary.”。
- **授权**。B2 共享账号校验基线和实际权限。服务账号另核对自身按对象名排序的对象名、权限代码与锁列的 SHA-256。B3 将 B2 授权视为 v1，共享账号 v1 以基线摘要标识，之后的版本以 `desired.sql` 的 LF 摘要标识。当前角色须满足 `min_compatible_grants_version ≤ 程序授权版本 ≤ grants_version`，同版本还须匹配摘要。期望版本仅供诊断，缺少已生效清单时拒启。
- **明细**。B3 逐项核对当前角色的 `runtime_active_grants` 和真实 ACL。已登记服务账号同版须与二进制内嵌清单的对象、权限和锁列完全一致。仅当库端授权版本领先时，整表 UPDATE（含 `u` 且 `lock_column` 为空）可覆盖锁读 `l`，其余必需权限仍须逐项保留。版本、摘要、下限各自必须唯一且非空。
- **新角色**。非共享角色的初始授权版本为 1。未在本二进制的 `service_grants.sql` 登记时，程序授权版本为 0。仅当 `grants_version >= 1` 且 `min_compatible_grants_version = 0` 时，允许仅用已生效明细与真实 ACL 比对。登记了该角色的二进制按自身清单管理。
- **启动**。保留当前角色、成员关系、属主、对象和列权限、只追加策略与账本隔离检查。有效授权清单的兼容下限高于程序授权版本时，拒启并提示升级二进制，不重验。其他授权不一致时先关闭事务，间隔 1 秒用新事务重验，最多重验 3 次，受启动超时约束。权限持续缺失或多出均拒启。基线摘要不同的旧库须重建，步骤见[部署文档](../compose.md#数据库账号与回滚)。

共享库 `internal/data/schema/migrations` 从 `0001_baseline.sql` 起连续编号，服务库 `internal/data/schema/<svc>/migrations` 各自从 `0001` 起检查，不并入共享库归属。服务名须在 [服务边界](service-boundaries.yaml) 登记，测试专用的 sample 单独登记。每个迁移目录的父包须完整且独占地嵌入磁盘迁移链，祖先包不得重复嵌入。[构建上下文检查](../../tools/archguard/docker_context_test.go)对后端镜像各 `ASTER_COMMAND` 入口执行 Linux 目标的 `go list -deps`，用 Moby 匹配器逐项核对主模块依赖并集的 `EmbedFiles` 与 `.dockerignore`。服务入口及其装配只能引入本服务的迁移资产。写路径扫描覆盖整个 schema 子树，仅根包与 `schema/migrate` 可执行平台 SQL。

[独立库模板](../../internal/data/schema/template/0001_infra.sql)包含通用审计、消息发件与收件、任务和收据等基础设施。[archmap](../../tools/archmap/sql_inventory.go) 校验文件头和过程体。模板原件、名为 `0001_infra.sql` 的迁移文件或声明 `template-version=1` 的文件，均须使用文件名 `0001_infra.sql`，首行必须为 `-- aster:template-version=1`，换行统一为 LF 后的 SHA-256 必须与登记值一致。其他模板版本均被拒绝。

[archguard](../../tools/archguard/service_boundaries.go) 禁止直接嵌入 `schema/template/` 下的文件。独立库复制到本服务的迁移目录后再嵌入，领域表从 `0002_domain_baseline.sql` 起追加。共享迁移链禁止安装模板。

独立库的[审计与发件](../../internal/data/outbox/standalone.go)使用通用范围列。`AppendAuditMessageTx` 按消息和作用域匹配审计行，从中读取发生时间，再调用 [`AppendMessageTx`](../../internal/data/outbox/message.go) 在本库事务提交前发件。独立库和共享库共用[运行账号授权脚本](../../deploy/postgres/provision-runtime.sql)。`message_outbox` 必须是迁移账号拥有的普通表。共享库另有业务事件日志，`event_outbox` 也须满足相同的属主和表类型要求。

#### 非事务索引与恢复

仅首条 SQL 前的行注释可声明 `-- aster:key=value`，重复或错位的指令会被拒绝。默认 Expand 继承下限，Contract 通过 `min-compatible-version` 抬高下限，禁止超过本文件版本。执行 Contract 前确认旧 API、Worker、CLI 均已退出且回滚窗口已过。CLI 的 `ONES_MIGRATION_TIMEOUT` 限制总时长，单条语句默认使用剩余时间，无截止时间时才回退到 5 分钟。单次等锁默认 5 秒且不超过语句时限。仅在尚未落下待恢复行时对等锁超时退避重试两次。锁超时无法保证读请求完全不排队。

非事务文件只收一条并发建删索引语句。限当前 schema、普通表、简单列名的 B-tree，可建唯一索引。删除时须在头部固定原索引定义。下面示例假设文件版本为 0003。

```sql
-- aster:phase=contract
-- aster:min-compatible-version=3
-- aster:no-transaction=true
-- aster:index-definition=CREATE INDEX old_idx ON example_table USING btree (id)
DROP INDEX CONCURRENTLY old_idx;
```

常规迁移遇到 `applying` 立即停止。核查失败原因及对象来源后，使用同一版迁移镜像执行 `ones migrate --recover=0003`。锁内复核表、属主与 `pg_get_indexdef`，定义或归属异常即停止。

- DROP 首次执行要求目标存在，写入 `applying` 时记录 `target_oid`。恢复与完成复核同时检查原名称和 OID。两者都消失才可确认删除，原 OID 改名或移至其他 schema 时保留 `applying`。同名同定义的新索引也会被拒绝，不能用确认参数覆盖。
- CREATE 恢复时若目标缺失则补建。若有残留，先核对 DDL 记录及目录中的 OID，确认来源后执行 `ones migrate --recover=0003 --confirm-index-oid=12345`，将示例值替换为实际 OID。确认匹配后，有效且就绪的索引直接沿用，无效残留才清理重建。来源不明时停止。

恢复全程保留原行及下限，成功后原地改为 `applied`。再次中断仍按同一版本恢复，禁止删行重跑。恢复完成后再运行常规迁移与授权。

共享库用 `make check-schema`。独立库用 `scripts/task.ps1 -Task check-schema` 指定 `-MigrationEntry`、`-MigrationDirectory` 和 `-MigrationFirstFile 0001_infra.sql`，核对两次空库迁移与首次库重跑的结构指纹、账本和文件摘要。

[独立库测试](../../internal/data/schema/template_integration_test.go)在空库上应用模板和样例业务表，核对表结构、授权与[消息提交顺序](../../internal/data/schema/template_events_integration_test.go)。包检查器为 `cmd/sample` 及其夹具保留 `sample_test` 分类，生产包禁止导入。样例入口和 `sample_noop` 队列须在 `test/svctemplate/manifest.yaml` 单独登记。仅 `internal/infra/discovery` 可直接依赖 `k8s.io/`。

## Sync Gate 1 · 统一架构清单（M1）

合仓后由仓库根目录 `docs/arch/` 维护架构文档和表归属。同步调整 `archmap` 的输出位置、`archguard` 的登记读取路径和自测夹具。自测在独立临时目录中按合仓后的父子目录布局建夹具。候选仓从干净检出验证守卫和 `archmap -check`，并确认原冻结提交 `0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5` 仍可按原 SHA 归档。切换完成后移除模块目录副本。

## Wave B · SQL 与平台依赖契约（M5）

- `internal/data/<context>` 和 `internal/data/query/<context>` 在可检查的调用点执行 SQL。条件变化用明确的分支选择静态语句，通过绑定参数传值，共用已登记的 `authzsql` 谓词。新增表达式能力时为守卫提供正向与负向测试。
- `internal/data/db` 提供事务、保存点、重试与已取得结果的扫描。受管包的边界使用具体业务操作或有类型的查询接口。架构自测已覆盖已知驱动入口，自定义签名和闭包仍需通过接口设计与代码评审核查。
- 同层依赖只登记实际需要的单向包对。`biz`、`service`、`server`、`cmd/server`、`cmd/internal/cli` 和 `internal/data` 根包禁止直接执行 SQL，跨域事务调用由表所有者实现的命令。

`cmd/archmap -check` 分别从冻结提交与当前工作树重算结构清单。对当前结构的获准变更，[`active_schema`](active-write-paths.yaml) 记录 SQL 文件的规范化 SHA-256、具体外键动作和身份切换中新增、移除及替换的精确对象和维护写路径。架构门禁将登记的变更应用到冻结清单，再比对当前结构和摘要。PG 17 运行角色测试验证历史表的写权限。

Wave B 已将 Tier C 业务副作用移入 Go 事务。后续改动继续核对触发器、外键完整定义和有效状态，覆盖 `MATCH` 与 `NOT VALID`，并用删除或定义变更的负向用例验证门禁。
