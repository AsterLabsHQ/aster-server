# 限界上下文与交互关系

本页记录 Wave B 完成后的领域边界。拆分前的调用保存在 [冻结依赖图](dependency-map.md)，当前 PostgreSQL 表的写入所有者以 [写归属登记](table-ownership.yaml) 为准。

| 上下文 | 独占的业务事实 | 给其他上下文的契约 |
|---|---|---|
| `identity` | 个人和托管账号、租户成员与所有者、组织目录、权限组、账号与成员会话 | 提供成员主体与实时目录事实。平台写入口验证独立账号会话，组织业务入口验证目标 Host 与租户一致。 [主体](../../internal/kernel/authz/subject.go) · [目录](../../internal/domain/identity/tenant_directory.go) |
| `definition` | 空间/项目、发布配置和模板生命周期、类型及不可变流程快照 | 向工作项提供发布版本、类型和固定工作流，向所有查询提供范围和可用配置坐标。 [空间治理](../../internal/domain/definition/spaces.go) · [项目定义](../../internal/domain/definition/project_definition.go) |
| `workitem` | 工作项、任务、普通关联、角色与指派、节点执行台账、附件绑定、工作项生命周期 | 给计划/评审提供窄工作项与节点命令，公开按主体投影的节点和工作项数据。 [写路径](../../internal/domain/workitem/records.go) · [节点](../../internal/domain/workitem/record_node_runtime.go) |
| `planning` | 排期、依赖、草稿/发布、基线、区域节假日、计划团队和生成交付物关系 | 提供可用时段、节点计划门禁和图依赖事实。变更工作项或节点运行态经用例协调。 [排期](../../internal/domain/planning/record_plan_schedule.go) · [交付物](../../internal/domain/planning/record_plan_deliverable_generation.go) |
| `review` | 评审要素与问题关系、轮次结论、问题闭合门禁 | 提供可阻断节点完成的计划与评审事实。新问题的工作项和评审绑定在同一用例事务。 [问题写入](../../internal/domain/review/issues.go) · [问题门禁](../../internal/domain/review/gates.go) |
| `crossspace` | 空间关系、双端方向授权、字段/流转/节点同步规则、同步任务和收据 | 以双端授权与当前版本证明调用目标域命令。收据可供当前端授权查看。 成员或安装凭据经 HTTP 授权后进入域服务。 [HTTP 适配器](../../internal/api/crossspace/handler.go) · [事务协作者](../../internal/api/crossspace_composition.go#L15) · [同步领取](../../internal/domain/crossspace/worker.go#L31) |
| `automation` | 规则版本、触发器、运行记录、消费水位与定时事件 | 规则执行发布者和应用安装需有当前业务权限。经用例触发工作项、通知等动作。 [事件 worker](../../internal/domain/automation/worker.go) |
| `notification` | 成员收件、未读归并、标读、渠道配置和渠道发件 | 接收域事件作为来源并生成按受众呈现的内容。标读与是否可读都使用当前作用域权限。 [收件事实](../../internal/domain/notification/member_notifications.go) · [归并](../../internal/domain/notification/member_notification_merge.go) |
| `openplatform` | 应用、安装、项目授权、订阅、Webhook 投递与管理审计 | 项目业务授权仍走域的权限点。订阅和投递按授权代际与当前可披露事实裁剪。 [安装授权](../../internal/domain/openplatform/application_grants.go) · [订阅](../../internal/domain/openplatform/event_subscriptions.go) |
| `importexport` | 导入配置与会话、行映射/错误、运行态批次与回执 | 调用共享工作项创建用例，支持逐行保存点与成员或安装的范围证明。 [导入执行](../../internal/domain/importexport/worker.go) |
| `search` / `views` | 搜索文档和最近访问；视图配置、度量/全景等投影定义 | 搜索和分析按只读查询层组织，行/字段权限、受众与排序在查询前收拢。视图/索引的业务维护由本域写路径承担。 [搜索](../../internal/app/query/search/service.go) · [全景](../../internal/app/query/panorama/service.go) |
| `eventkit` / `platform` | 事务发件、审计信封、relay 和技术投影；迁移及平台基础能力 | `authz` 与事件协议为共享内核。业务域经项目事件用例协调事务内的生产回调，事务与公共规则由下层提供。 [发件入口](../../internal/kernel/events/outbox.go#L47) · [中继](../../internal/kernel/events/relay.go) |

## 三条交互通道

| 通道 | 方向和边界 | 当前源码 |
|---|---|---|
| 同步命令编排 | 接入层 → `usecase` → 各域窄命令。编排明确租户、应用或成员权限、事务、锁和保存点。域拥有自己的写表，编排多个域在同一 PG 事务完成需要原子的动作。 | 导入 → 工作项创建 → 生成计划交付物。节点完成 → 评审/计划门禁 → 工作项节点台账。跨空间同步 → 双端验证 → 目标命令。 [导入](../../internal/domain/importexport/worker.go#L613) · [节点](../../internal/domain/workitem/record_node_runtime.go#L710) · [写回](../../internal/domain/crossspace/worker.go#L154) |
| 只读查询投影 | 接入层 → `query` → 登记的只读事实与共享 SQL 谓词。按主体和范围合并数据，排序前裁剪，保留稳定游标/投影修订。查询之间共享谓词，域的写事务保留当前数据验证。 | 项目列表、树形、全景、搜索及跨项目查询。 [列表](../../internal/app/query/workitem/query_sql.go) · [树形](../../internal/app/query/views/tree_sql.go) · [搜索](../../internal/app/query/search/records_sql.go) |
| 异步领域事件 | 业务命令 → 审计/事务发件协议 → 通知、自动化、开放平台等各自消费者。事件可见范围与排序的调整单独验收。 | 项目事件用例写入审计及发件箱，并在同事务调用原生业务生产器。项目和空间 relay 由发件命令分配分区序号。补拉与自动化使用项目出箱位置。 [事务内事件编排](../../internal/app/command/projectevents/service.go#L34) · [发件与取号](../../internal/kernel/events/outbox.go) · [消费水位](lock-and-cursor-map.md#水位排序锚点及恢复语义) |

拆分后的方向为 L5 接入/组装 → L4 用例与查询 → L3 业务域 → L2 共享授权、事件协议 → L1 技术平台。同层读取依赖登记为单向契约。业务跨域写需要通过域命令，由上层协同事务和事件，不通过直接 SQL 越过写归属。Tier C 的业务副作用由领域命令在同一事务执行，数据库继续维护登记的约束和 Tier A、Tier B 触发器。 [写归属登记](table-ownership.yaml)

## Wave B 首个端到端切片

首个切片是 `planning` 域的**区域节假日维护**。冻结版仅涉及 `platform_holiday_calendars` 和 `platform_holiday_calendar_days` 两张写表。两条相关外键分别是日历维护者关联 `users` 的 `SET NULL` 和日历头到明细的 `CASCADE`。没有入站工作项或项目外键。对照切片 `tenant_planning_teams` 至少有自身到租户及四张表到团队的五条基线外键，影响成员、部门、空间、事件的关联。 [节假日 DDL](../../internal/platform/schema/migrations/0001_baseline.sql#L6467) · [团队外键](../../internal/platform/schema/migrations/0001_baseline.sql#L6195)

该切片已有四个会员 HTTP 入口、一个受信 CLI 导入入口、迁移种子入口，以及租户工作日历的两个查询调用点。写路径通过头表 UPSERT 稳定 `(region, year)` 后替换日期行；保留平台管理员检查、CLI 独立权限入口、种子幂等性和未来排期重新计算时的读约束。已完成窄领域接口与 API/CLI/种子/查询调用迁移，并移除旧 Store 方法。验收覆盖节假日维护、排期预览及既有排期不会被自动重排的集成用例。 [HTTP](../../internal/api/authorization_http_routes.go#L122) · [CLI](../../cmd/ones/main.go#L236) · [种子](../../internal/platform/schema/migrate.go#L70) · [查询](../../internal/domain/planning/work_calendar.go#L102) · [写事务](../../internal/domain/planning/holiday_calendar.go#L331) · [排期回归](../../internal/api/holiday_calendar_integration_test.go#L315)

**首切片事务契约（M3）**。由启动和测试组装入口接入 `planning` 的专用种子操作，保持迁移 advisory 锁、迁移账本和内置种子在同一事务中。重复迁移跳过已存在的区域年份。租户日历的两个查询入口沿用调用方事务和快照。种子迁出时同步修改活跃维护写路径扫描和归属登记（[活跃写路径迁移登记](active-write-paths.yaml)），保留冻结清单的复现能力。验收包括空库首次迁移、重复迁移、种子失败回滚和既有排期不自动重排。 [迁移锁和事务](../../internal/platform/schema/migrate.go#L34) · [种子实现](../../internal/domain/planning/holiday_calendar.go#L163) · [写路径扫描](../../internal/tools/archmap/sql_paths.go#L29)

## Wave B · 核心域单一写入归属（M4）

`tasks` 的单一写入所有者是 `workitem`。工作项创建与节点绑定修订走领域命令，规划域保有依赖和排期表。需要原子跨域变更时，由用例在同一事务调用窄命令。切片内同步修改当前归属登记，并验证创建、节点绑定、排期与事件一起提交或回滚。 [工作项创建](../../internal/domain/workitem/records.go#L631) · [节点绑定修订](../../internal/domain/planning/record_node_tasks.go#L39)

`idempotency_keys` 通过事务内共享操作写入幂等收据。共享接口保留操作、成员或应用安装、项目与适用的工作项范围，收据与业务结果同事务提交。验收覆盖重复键、不同操作和主体的隔离，以及事务失败时收据回滚。 [工作项收据](../../internal/domain/workitem/records.go#L248) · [工时收据](../../internal/domain/planning/work_time_entries.go#L417) · [收据约束](../../internal/platform/schema/migrations/0001_baseline.sql#L2375)

Wave B 的查询层和 `platform/db` 接入按 [架构门禁的 SQL 契约](architecture-guard.md#wave-b--sql-与平台依赖契约m5) 验收。
