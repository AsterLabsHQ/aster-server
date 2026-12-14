# 架构门禁

在后端 Go 模块目录执行以下命令。此命令也是 `make check-arch` 的接入入口。

```sh
go test -mod=readonly -count=1 ./tools/archguard
```

## 分层与依赖方向

`aster-server` 采用 [Kratos Layout](https://github.com/go-kratos/kratos-layout) 的顶层结构。`internal` 下面按职责分层，`biz`、`service` 和 `data` 内部再按限界上下文划分。依赖方向由 [包检查器](../../tools/archguard/packages.go) 的 `TestArchitecture` 验证。

| 目录 | 职责和依赖边界 |
| --- | --- |
| [internal/biz](../../internal/biz) | 定义模型、不变量、业务用例和仓储接口。业务包仅依赖登记过的业务包，禁止依赖 HTTP、Kratos、数据库驱动和存储客户端。 |
| [internal/data](../../internal/data) | 实现 `biz` 定义的接口，持有事务、锁和外部客户端。`data/query` 下为只读投影，`data/tx` 定义只能在事务内使用的协作接口。根包负责组装数据访问对象。 |
| [internal/service](../../internal/service) | 解析请求、转换主体、调用业务接口、映射响应和错误。禁止引用具体的数据实现。 |
| [internal/infra/discovery](../../internal/infra/discovery) | 服务注册、订阅、实例过滤与连接回收。只允许依赖本仓的 `conf`，禁止 SQL。注册中心 SDK、凭据及协议后缀仅在该包处理。 |
| [internal/server](../../internal/server) | 创建 Kratos HTTP 和内部 gRPC 服务并注册路由、中间件和凭据检查。通过接口接收已构造的业务能力。 |
| [internal/conf](../../internal/conf) | 从环境变量加载、校验并脱敏各进程的配置。配置样例放在 [configs](../../configs/server.env.example)。 |

各层在本包的 `ProviderSet` 中声明构造函数。[data](../../internal/data/data.go) 通过 `wire.Bind` 将仓储实现绑定到业务接口，[biz](../../internal/biz/biz.go) 提供用例，[service](../../internal/service/service.go) 提供调用方适配器，[server](../../internal/server/providers.go) 提供 HTTP 服务。[cmd/server/wire.go](../../cmd/server/wire.go) 通过 `wire.Build` 组装 Kratos 应用。[命令行注入入口](../../cmd/internal/cli/wire.go) 选择进程资源、独立工作进程和运维命令需要的依赖。修改依赖后执行 `make wire`，将受影响的 `wire_gen.go` 一并纳入版本控制。`make check-wire` 和 `make check-arch` 都会检查生成文件是否与声明一致。

[程序入口](../../cmd/server/main.go) 调用 Wire 生成的函数构造 [CLI](../../cmd/internal/cli/run.go)，由 CLI 解析命令和管理资源。[日志构造函数](../../cmd/internal/cli/log.go) 使用 Kratos v3 的 `log.NewLogger` 包装 JSON 处理器。CLI、HTTP 中间件和 `kratos.Logger` 使用同一个 `*slog.Logger`。`TestServerEntryPointLayout` 将 `cmd/server` 中的 Go 文件限定为 `main.go`、`wire.go` 和 `wire_gen.go`。测试跟随被测包，压测参数在 [tools/bench](../../tools/bench/command.go) 中解析。

`TestServerEntryPointLayout` 通过 `go list` 发现 `cmd` 下所有可执行包，逐个检查入口和本包的 Wire 文件对。[独立 HTTP 入口](../services.md)共用[进程日志与观测](../../cmd/internal/process/process.go)。网关只装配本侧的生成路由表、服务发现和转发器，`TestGatewayDependencies` 检查传递依赖。领域服务按[服务依赖集](../../internal/server/providers.go)装配所需端口。所有业务路由在兼容入口与服务入口之间共用声明，归属和网关范围由[路由分区测试](../../internal/server/gateway_test.go)与 OpenAPI 测试共同核对。新增独立入口需在[包检查器](../../tools/archguard/packages.go)登记。

[发现适配器](../../internal/infra/discovery/registry.go)实现 Kratos `registry.Registrar` 和 `registry.Discovery`。应用、网关和 Wire 仅使用通用发现接口、稳定服务名和协议。[包门禁](../../tools/archguard/packages.go)拒绝其他生产包直接导入注册中心 SDK 或其专用适配器。同步认证的 [Protobuf](../../api/identity/v1/identity.proto) 属于内部传输契约，禁止业务包引入 gRPC。验证命令见[服务说明](../services.md)。

同一命令的各个组件共用[数据库连接池和事务管理器](../../internal/data/resources.go)。[Kratos 应用](../../internal/server/app.go) 在租户检查通过后按配置启动内嵌工作进程。Kratos 停机钩子与 Wire 生成的清理函数共用一次关闭操作，确保工作进程退出后再关闭数据库。`api` 保留 OpenAPI 契约，`pkg/telemetry` 提供通用观测能力，`test/testworld` 放置测试夹具，`tools` 存放架构与性能工具。

以计划发布为例，[HTTP 适配器](../../internal/service/planning/record_plan_draft.go) 解码请求，[业务用例](../../internal/biz/planning/scheduling_usecase.go) 决定预览复核、应用变更、建立基线和发出事件的顺序。[PostgreSQL 适配器](../../internal/data/planning/scheduling.go) 锁定草稿并在同一事务内执行回调。任意一步失败都会回滚。业务测试可以用 [内存替身](../../internal/biz/planning/scheduling_usecase_test.go) 验证执行顺序。

`TestArchitecture` 通过 `go list -json` 检查生产包与测试包，限定同层包之间可用的依赖。测试夹具和集成测试可使用单独登记的依赖。退役路径 `internal/store` 保持删除，禁止直接或传递引用。`internal`、`cmd`、`api`、`pkg`、`test` 和 `tools` 保持在同一个 Go 模块内。检查遵循当前 `GOOS`、`GOARCH`、CGO 和默认构建标签。

[通用故障诊断](../../pkg/telemetry/diagnostics.go)在一次有界遍历中收集错误类型和分类。只有 `internal/server` 根包、`cmd/internal/cli`、`internal/data/eventbus` 和 `pkg/jobrunner` 可以传入 [PostgreSQL 标识符提取器](../../pkg/telemetry/pglog)。网关、共享 HTTP 过滤器和进程入口只依赖通用诊断，避免把数据库驱动带入网关。

## SQL 所有权

第二道检查读取 [冻结表归属登记](table-ownership-frozen.yaml) 与 [活跃写路径迁移登记](active-write-paths.yaml)，从当前工作树重新解析 `internal/data/schema` 的 PostgreSQL 基线、该包的引导写路径和领域维护写路径。它同时核对 [当前表归属](table-ownership.yaml) 和冻结登记允许的变动，包括 15 个已迁出的 Tier C 触发器。Tier A、Tier B 的定义与原有副作用逐项核对。维护写路径由表所有者对应的受管包执行。Schema 包的基线与演示 SQL 从固定文件嵌入。运行时探针仅查询经标识符转义的 `runtime_schema_status` 视图。受管生产代码按 Go 类型识别 `database/sql` 和 pgx 执行入口，检查写入目标、已登记函数的传递写入及 `CopyFrom` 的目标表。

门禁可以解析 Go 常量、由已知片段拼接的语句，以及初始化后未重新赋值或取地址的局部变量。登记的 `authzsql` 构造器可进入 `WHERE`、`ON`、`HAVING`、`WHEN` 或布尔运算符后的谓词位置。解析时检验片段保留为独立词法单元，引号、注释、表名等位置会被拒绝。无法解析的运行期语句、驱动预编译名、批次执行和表名会在调用行报错。数据库运行角色继续控制部署时的真实写权限。

负向自测通过临时 Go 模块把低层包直接依赖高层包，以及把新域模块的写语句指向其他域的表，分别调用门禁并断言具体错误。相关正向用例覆盖经登记的组装依赖和域内写入。

跨空间授权快照由 [snapshot](../../internal/data/crossspace/snapshot/authorization.go) 在调用方事务内捕获。该适配器只允许执行登记的 `capture_cross_space_event_authorizations` 语句，[负向测试](../../tools/archguard/writes_test.go) 覆盖额外写入和其他语句。

## 服务边界与耦合基线

[服务边界登记](service-boundaries.yaml)按一服务一库的目标维护。已部署服务登记可执行入口。计划中的服务通过 `split_from` 指定当前承载接口的已部署服务，并至少拥有一个领域、一张表或一项任务。文件上传和下载入口在 `workitem`，文件与媒体表从 `platform` 逐表划给 `asset`。跨空间和导入导出仍归 `workitem`，列为候选服务。网关不持有业务表。

`TestServiceBoundaries` 从工作树重新解析[应用表及写入领域](table-ownership.yaml)。业务表按领域归属，`platform` 和 `eventkit` 逐表登记，迁移账本不计入应用表。`space_event_outbox` 只服务于 `space_audit_events`，归 `project`。同一张表不能登记两个业务归属。以下两个逐表标记可覆盖领域归属，基线均按基础设施统计。

- `per_service_infra` 由各服务在自己的库中维护。`idempotency_keys` 是本地收据表，计划服务创建工时时，收据与工时、发件箱同事务提交。
- `retiring` 随登记中注明的阶段退役，不进入服务模板。`event_projection_counts` 只供 `project-events` 的 `scope-activity-v1` 计数投影使用，计划在 B4 一起退役。

`jobs` 登记调度方。`job_writers` 只能补充 `jobs` 中已有的任务，写入方必须是已登记且与调度方不同的服务。`cross_project_node_start` 由 `planning` 调度，`workflow_upgrade` 由 `project` 调度，节点启动和实例迁移都由 `workitem` 写入。

任务检查从生产包收集 [jobrunner](../../pkg/jobrunner) 的 `Queue` 字面量、`Periodic` 调用和[租约键](../../internal/data/jobs/store.go)的 `jobs.Key.Queue`，合并去重后核对漏登和多登。`agent_run` 直接通过租约认领。

**authzsql 与租约队列：可识别构造 / 报错构造**

下表是封闭清单。扫描器按 Go 类型和调用位置识别诊断文本、SQL 片段与队列来源。除表中列出的例外，无法解析的构造一律报错。

| 范围 | 可识别构造 | 报错构造 |
| --- | --- | --- |
| 诊断文本 | 跳过仅供内建 `panic`、`errors.New`、`fmt.Errorf` 和标准库 `log` 的 Print、Panic、Fatal 系列及 `Output` 输出的消息。`log/slog` 和 Kratos v3 `log` 仅跳过 Debug、Info、Warn、Error 及其 Context 变体、Log、LogAttrs 的消息参数，另含 `slog.NewRecord` 的消息 | 同名的其他函数、结构化日志字段、与非诊断用途共享的字符串仍接受 SQL 检查 |
| [授权模板](../../tools/archguard/service_authz.go) | 字面量、常量、类型转换、局部变量、`Value.text`、`+`、顺序赋值和追加、常量标识符分支、显式或命名返回、本包直接调用和方法表达式。`fmt.Sprintf` 支持 `%s`、`%v`、索引和 `%%`，`strings.Join` 支持字面量切片和常量分隔符 | 闭包改写或取址使变量在整个函数内不确定。无法组装的字符串调用或拼接报错 |
| 容器与实参 | 每处字符串表达式独立组装并检查，包括复合字面量的元素、键和值、函数实参和嵌套调用结果。解析不了的 map 或切片索引、未知接收者用占位符表示，允许放在 `TRUE AND` 后的谓词位置 | 占位符处于关系名位置、紧跟限定点、与字面量拼成标识符或无法确定其表达式位置时，报 `dynamic SQL relation cannot be ruled out`。索引处允许谓词也不能豁免容器内的检查 |
| 标量操作数 | [引用构造器](../../internal/data/authzsql/references.go)校验的 `Ref`、`identifier`、`Alias.name`，由受检构造器产生的 `Value.text`、`Rule.reference`、`GroupIDs.value`，以及 `strconv.Itoa` 的数字。允许 `Param` 拼接绑定位置、`Column` 拼接限定列名 | 标量不能充当关系名。检查每处 `Value.text` 构造和写入，拒绝取其地址 |
| 表达式中的 `FROM` | `IS [NOT] DISTINCT FROM` 的右侧可以是受检标量。`EXTRACT`、`SUBSTRING`、`TRIM`、`OVERLAY`、`POSITION` 的参数层按表达式处理 | 嵌套子查询和外层查询各自检查真实的表来源，动态表名仍报错 |
| 关系名 | 迁移清单中的表、视图和函数，包内 SQL 字面量定义的 CTE，同一模板的关系别名。内置表函数限 `jsonb_array_elements`、`jsonb_array_elements_text`、`unnest` | 未知名称报 `unknown relation`，包括只出现在字面量中的表名前缀。别名不能跨模板使用 |
| [队列与租约键](../../tools/archguard/service_jobs.go) | `Queue.Name`、`Key.Queue` 构造时用非空常量或未改写、未取址的稠密常量列表遍历值。值转换链须回溯到受检字面量。直接调用 `Periodic` 的第一参和 `scanAutomationJob` 的第三参逐处检查 | 间接调用、名称不明、构造后改写队列字段或取其地址。对 `jobs.Key`、`jobrunner.Queue`、`files.task` 统一忽略结构体标签，覆盖别名、同布局类型和嵌入字段。指针转换任一端匹配即拒绝，预声明 `nil` 的类型化不产生队列 |
| [整体写入与零值](../../tools/archguard/service_jobs_sources.go) | 三种受保护布局的全零字面量不登记队列，包括显式写出零值和 `return jobs.Key{}, err`。只要有字段非零，就按构造规则检查 | 整体取址（如 `json.Unmarshal(data, &k)`）或用非字面量整体赋值（如 `k := load()`）使变量来源不确定。零值或不确定的值流入 `Claim`、`ClaimTx`、`SettleTx`、`Start`、`RunQueues` 或文件任务的 `jobKey` 时在调用处报错 |
| 执行点的来源 | 允许直接传入受检字面量、只含一条返回受检非零字面量语句的构造器调用、受检的 `Periodic` 结果及未改写的透传参数和候选字段。切片和数组检查字面量元素、追加值、索引和遍历来源 | 单个键或队列的普通函数返回值赋给变量后再执行仍报错。通过方法值等间接调用传入受保护类型也要检查 |
| [文件任务](../../internal/data/files/worker.go) | 仅 `task.jobKey` 可使用接收者的 `queue`。核对 `QueryRowContext(...).Scan(...)` 的接收者、[候选查询](../../tools/archmap/sql_file_queues.go)第五列 `q.queue` 的 `CASE` 常量及第五个扫描参数 | 其他赋值、地址逃逸、投影或扫描参数不匹配，以及无法解析的候选查询 |

**残余边界**　扫描器不跨函数还原任意数据流。返回整个队列或候选列表的提供方在定义处检查构造，调用处不逐项展开其返回值。通过反射写入受保护布局或其嵌套字段超出静态分析范围，评审时需人工核对写入来源。

新增队列须在[服务边界登记](service-boundaries.yaml)的 `jobs` 中指定调度方。改变取值方式时同步更新[队列夹具](../../tools/archguard/service_jobs_test.go)。

[耦合基线](service-coupling.yaml)由 [archmap](../../cmd/archmap/main.go) 生成，按目标服务计算，包含以下四类关系。此基线的生产包清单与类型检查固定使用 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`。独立的 `CheckArchitecture` 仍按当前构建目标检查。

- **外键**按约束记录两端服务、来源表与列、引用表与列、删除及更新动作。部分列执行 `SET NULL` 时，`delete_sets` 记录目标列。仅一端属于基础设施的单列在 `infra_foreign_keys`，两端同属基础设施或同一服务的略去。
- **SQL 读取**按生产包和其他服务的应用表去重。沿用写归属检查的执行点和表达式解析，计入 Go 中的固定引导语句，略去嵌入的迁移和演示脚本。
  - [词法扫描](../../tools/archmap/sql_reads.go)识别 `FROM`、`JOIN`、`DELETE ... USING`、括号连接、逗号分隔的来源、`ONLY`、`LATERAL`、`TABLE` 和 `COPY ... TO` 的源表，排除删除目标。`COPY ... FROM` 的表按写入目标检查，输入流或文件不计为表来源。运行时命令仍受原有白名单约束。扫描不解析名称作用域，与真实表同名的公用表表达式（CTE）可能误报。
  - 读取视图时，沿嵌套视图和视图调用的函数展开到底表，按底表归属记录，便于核对 `security_invoker` 视图所需的读权限。单服务视图也参与展开。运行时 SQL 直接调用的函数和写入触发的触发器不在此处展开。
  - 调用处保留谓词占位并从执行点回溯 `authzsql` 常量。包内按上方封闭清单独立检查各处字符串表达式，即使片段随后被覆盖或从未执行。若需在几张表中选择，按分支返回各自完整的静态 SQL。
  - 授权包 `authzread`、`authzsql` 和任务积压查询 `backlog` 各自列出。涉及 `per_service_infra` 的跨归属读取也保留，统计业务服务之间的读取时排除上述共享来源和基础设施表。
  - 运行时与迁移的服务读取统一支持 `表`、`schema.表` 和 `数据库.schema.表`。任意数据库名和 schema 均按末段匹配，双引号内的点保留。扫描不解析当前数据库或搜索路径，异库、异 schema 的同名表可能多报。写入归属检查仍按原有限定名规则执行。
- **二进制依赖**从每个已部署入口沿 `go list` 的生产导入关系递归遍历，只统计其他服务在 `internal/data` 下的实现包和查询包。`biz` 和 `service` 层的跨服务导入不在这项门禁范围内。共享设施、授权包、事务协作接口和测试依赖不计入。`internal/data` 根包组装多个领域，因而一个入口可能带入全部其他服务的数据包。
  - 新增数据子包须能按[数据包路径](../../tools/archguard/service_boundaries.go)确定归属，共享包和 `tx/*` 接口包须显式列明。未分类的包即使没有 SQL 或未被入口引用也会报错。`tx/configmodel` 归 `workitem`，度量、全景和甘特图查询归 `insights`，工作项查询归 `workitem`。
- **同事务协作者与数据库对象**记录本地事务拆分前需要核对的装配和隐式依赖。静态引用只能说明存在协作路径，实际写入与事务范围仍需对照用例确认。
  - [同事务协作者](../../tools/archguard/service_collaborators.go)记在 `transaction_collaborators`。`assemblies` 用 `go/types` 从 `internal/data` 根包函数的返回类型或返回表达式确定所属服务。按函数体中引用的数据实现、查询包、`tx/<领域>` 接口和实际使用的变量类型归集其他服务。递归展开同一服务及无明确归属的本地辅助函数，遇到其他服务的构造函数只记该服务。
  - 根包在包级声明中用 `wire.Bind(new(I), new(*T))` 绑定跨服务接口时，按接口所在服务（消费方）指向具体类型所在服务（实现方）记录。除 `per_service_infra` 和共享接口包 `biz/workflow`、`biz/eventbus` 外，两端都必须能确定所属服务。根包自定义的包装类型也须满足这一要求。每个绑定在 `assemblies` 中用绑定表达式作函数名。例如 [SpacePermissionGroupMutations 绑定](../../internal/data/data.go)记为 `project → identity`。
  - `wire.NewSet` 直接注册数据子包构造函数时，按构造函数所在服务指向其参数中的 `tx/*` 接口所属服务记录，多处注册同一函数只计一次。根包的包级函数变量（如 `var hidden = func() { ... }`）不会像具名辅助函数一样递归展开，需人工核对其中的协作调用。
  - 无法确定唯一归属的多服务函数及共享组装包单列在 `composition`，例如 `NewDeliveryQueues` 和 `internal/data/projectevents`。`direct_imports` 按生产包路径对记录领域实现之间的跨服务直接导入，排除查询包和事务接口。`files`、`filestore`、`media` 归 `asset`，`webhook` 归 `openplatform`。
  - [数据库对象](../../tools/archmap/service_objects.go)记在 `database_objects`。服务基线对视图和函数使用与运行时读取相同的词法扫描，沿视图引用和函数调用展开读写表，同名重载合并。表写入归属清单保留原有读表口径。触发器按执行函数分组，合并挂载表及函数读写表。只列涉及至少两个业务服务的对象，基础设施表保留在表清单中，不计入服务数。

若授权 SQL 或租约队列必须保留特殊构造方式，在 PR 中说明调用点、允许的表或队列全集及约束依据。在[授权模板检查](../../tools/archguard/service_authz.go)或[队列检查](../../tools/archguard/service_jobs.go)中登记范围明确的例外，同时补齐可识别来源和拒绝未知来源的测试，随登记一起评审。单独更新队列清单或耦合基线无法放行未知来源。

评审按**只减不增**执行。减少耦合时重新生成清单，随改动一起提交。新增关系即使被其他删减抵消，门禁仍逐项报告。确需增加时，在 PR 中逐项说明原因和后续消除办法，经评审确认后更新基线。不要手改生成文件。

```sh
go run -mod=readonly ./cmd/archmap
go run -mod=readonly ./cmd/archmap -check
make check-arch
```

## Sync Gate 1 · 统一架构清单（M1）

合仓后由仓库根目录 `docs/arch/` 维护架构文档和表归属。同步调整 `archmap` 的输出位置、`archguard` 的登记读取路径和自测夹具。自测在独立临时目录中按合仓后的父子目录布局建夹具。候选仓从干净检出验证守卫和 `archmap -check`，并确认原冻结提交 `0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5` 仍可按原 SHA 归档。切换完成后移除模块目录副本。

## Wave B · SQL 与平台依赖契约（M5）

- `internal/data/<context>` 和 `internal/data/query/<context>` 在可检查的调用点执行 SQL。条件变化用明确的分支选择静态语句，通过绑定参数传值，共用已登记的 `authzsql` 谓词。新增表达式能力时为守卫提供正向与负向测试。
- `internal/data/db` 提供事务、保存点、重试与已取得结果的扫描。受管包的边界使用具体业务操作或有类型的查询接口。架构自测已覆盖已知驱动入口，自定义签名和闭包仍需通过接口设计与代码评审核查。
- 同层依赖只登记实际需要的单向包对。`biz`、`service`、`server`、`cmd/server`、`cmd/internal/cli` 和 `internal/data` 根包禁止直接执行 SQL，跨域事务调用由表所有者实现的命令。

`cmd/archmap -check` 分别从冻结提交与当前工作树重算结构清单。对当前结构的获准变更，[`active_schema`](active-write-paths.yaml) 记录 SQL 文件的规范化 SHA-256、具体外键动作和身份切换中新增、移除及替换的精确对象和维护写路径。架构门禁将登记的变更应用到冻结清单，再比对当前结构和摘要。PG 17 运行角色测试验证历史表的写权限。

Wave B 已将 Tier C 业务副作用移入 Go 事务。后续改动继续核对触发器、外键完整定义和有效状态，覆盖 `MATCH` 与 `NOT VALID`，并用删除或定义变更的负向用例验证门禁。
