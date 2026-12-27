# 限界上下文与交互关系

本页记录当前领域边界。各上下文的模型、规则和仓储接口位于 [biz](../../internal/biz)，持久化实现在 [data](../../internal/data)。[归属规则](../../tools/archmap/sql_ownership.go)为每张应用表指定唯一写入领域。[表归属清单](table-ownership.yaml)列出表、函数、触发器、外键和维护写入。

| 上下文 | 独占的业务事实 | 给其他上下文的契约 |
|---|---|---|
| `identity` | 个人和托管账号、租户成员与所有者、组织目录、权限组、账号与成员会话、组织登录服务与登录策略、验证码、组织邀请 | 提供成员主体与实时目录事实。平台写入口验证独立账号会话，组织业务入口验证目标 Host 与租户一致。 [主体](../../internal/biz/authz/subject.go) · [目录](../../internal/data/identity/tenant_directory.go) · [组织登录](../../internal/data/identity/connection_sign_in.go) · [邀请](../../internal/data/identity/invitations.go) |
| `definition` | 空间/项目、发布配置和模板生命周期、类型及不可变流程快照 | 向工作项提供发布版本、类型和固定工作流，向所有查询提供范围和可用配置坐标。 [空间治理](../../internal/data/definition/spaces.go) · [项目定义](../../internal/data/definition/project_definition.go) |
| `workitem` | 工作项、工作项预设、评论与回复、表情、普通关联、角色与指派、节点执行台账、附件绑定、工作项生命周期（含终止与冻结）、手动顺序、迭代范围、后台批量修改、成员工作交接 | 给计划/评审提供窄工作项与节点命令，公开按主体投影的节点和工作项数据。 [创建用例](../../internal/biz/workitem/record_creation_usecase.go) · [写路径](../../internal/data/workitem/records.go) · [预设](../../internal/data/workitem/presets.go) · [节点](../../internal/data/workitem/record_node_runtime.go) · [迭代移动](../../internal/data/workitem/sprints.go) · [范围维护](../../internal/data/workitem/sprint_scope.go) · [后台批量](../../internal/data/workitem/record_batch_job.go) · [工作交接](../../internal/data/workitem/handover.go) |
| `planning` | 任务、排期、依赖、草稿/发布、基线、区域节假日、成员工时与请假、计划团队和生成交付物关系 | 提供可用时段、节点计划门禁和图依赖事实。变更工作项或节点运行态经用例协调。 [发布用例](../../internal/biz/planning/scheduling_usecase.go) · [排期](../../internal/data/planning/record_plan_schedule.go) · [交付物](../../internal/data/planning/record_plan_deliverable_generation.go) |
| `review` | 评审要素与问题关系、轮次结论、问题闭合门禁 | 提供可阻断节点完成的计划与评审事实。新问题的工作项和评审绑定在同一用例事务。 [评审用例](../../internal/biz/review/usecase.go) · [问题写入](../../internal/data/review/issues.go) · [问题门禁](../../internal/data/review/gates.go) |
| `crossspace` | 空间关系、双端方向授权、字段/流转/节点同步规则、同步任务和收据 | 以双端授权与当前版本证明调用目标域命令。收据可供当前端授权查看。 成员或安装凭据经 HTTP 授权后进入域服务。 [HTTP 适配器](../../internal/service/crossspace/handler.go) · [事务协作者](../../internal/data/assembly/workitem/pipeline/crossspace.go) · [同步领取](../../internal/data/crossspace/worker.go#L32) |
| `automation` | 规则版本、触发器、运行记录、消费水位与定时事件 | 规则执行发布者和应用安装需有当前业务权限。经用例触发工作项、通知等动作。 [事件 worker](../../internal/data/automation/worker.go) |
| `notification` | 成员收件、未读归并、标读、个人通知设置、到期提醒、渠道配置、渠道和邮件发件 | 接收域事件作为来源并生成按受众呈现的内容。标读与是否可读都使用当前作用域权限。 [收件事实](../../internal/data/notification/member_notifications.go) · [归并](../../internal/data/notification/member_notification_merge.go) |
| `openplatform` | 应用、安装、项目授权、订阅、Webhook 投递与管理审计 | 项目业务授权仍走域的权限点。订阅和投递按授权代际与当前可披露事实裁剪。 [安装授权](../../internal/data/openplatform/application_grants.go) · [订阅](../../internal/data/openplatform/event_subscriptions.go) |
| `importexport` | 导入配置与会话、行映射/错误、运行态批次与回执、后台导出 | 调用共享工作项创建用例，支持逐行保存点与成员或安装的范围证明。 [导入执行](../../internal/data/importexport/worker.go) · [导出](../../internal/data/importexport/exports.go) |
| `search` / `views` | 搜索文档和最近访问；视图配置（含快捷筛选）、度量/全景等投影定义、工作项状态时段 | 搜索和分析按只读查询层组织，行/字段权限、受众与排序在查询前收拢。视图/索引的业务维护由本域写路径承担。 [搜索](../../internal/data/query/search/service.go) · [全景](../../internal/data/query/panorama/service.go) |
| `event` / `outbox` / 技术设施 | 审计、业务事件日志、消息发件与收件、迁移及平台基础能力 | `authz` 与事件协议为共享内核。各域在写事务中提供事实，`event` 按目录计算[客户快照](../../internal/biz/event/snapshot.go)。项目事件用例协调写入与生产回调。 [事件日志](../../internal/data/outbox/outbox.go#L48) · [消息中继](../../internal/data/outbox/message_relay.go) |

## 三条交互通道

| 通道 | 方向和边界 | 当前源码 |
|---|---|---|
| 同步命令编排 | `service` → `biz` 用例 → 各域仓储接口。按[命令一致性表](command-consistency.md)和[写归属](table-ownership.yaml)核对租户、应用或成员权限、锁序、保存点与回滚范围。各域只写自己的表。需原子提交的跨域操作在同一 PG 事务中调用所属域命令，一并提交业务、审计与发件箱。 | 导入 → 工作项创建 → 生成计划交付物。节点完成 → 评审/计划门禁 → 工作项节点台账。跨空间同步 → 双端验证 → 目标命令。 [导入](../../internal/data/importexport/worker.go#L816) · [节点](../../internal/data/workitem/record_node_runtime.go#L858) · [写回](../../internal/data/crossspace/worker.go#L275) |
| 只读查询投影 | `service` → `biz/query` 读取接口 → `data/query` 实现。先按主体、租户和授权范围裁剪，再排序、分页或聚合，保留稳定游标/投影修订。查询之间共享谓词，域的写事务保留当前数据验证。 | 项目列表、树形、全景、搜索、工作项预设、迭代列表与报告、多工作项历史及跨项目查询。 [项目读取接口](../../internal/biz/query/workitem/project.go) · [工作项预设](../../internal/data/query/workitem/presets.go) · [迭代](../../internal/data/query/workitem/sprints.go) · [多工作项历史](../../internal/data/query/workitem/history.go) · [列表](../../internal/data/query/workitem/query_sql.go) · [树形](../../internal/data/query/views/tree_sql.go) · [搜索](../../internal/data/query/search/records_sql.go) |
| 异步领域事件 | 业务命令 → 审计/事务发件协议 → 通知、自动化、开放平台等各自消费者。按[事件契约](../../api/events.md)和[任务租约](background-jobs.md#租约和失败)核对顺序、幂等键、租约和失败恢复位置。事件可见范围与排序的调整单独验收。 | 项目事件用例[收集事实](../../internal/data/projectevents/facts.go)，将审计、内部事件和可公开的快照一并写入，再调用原生业务生产器。项目和空间事件在提交前按作用域分配日志序号。订阅补拉、Webhook 和自动化按项目内提交顺序读取。 [事务内事件编排](../../internal/data/projectevents/service.go#L66) · [发件与取号](../../internal/data/outbox/outbox.go#L145) · [消费水位](lock-and-cursor-map.md#水位排序锚点及恢复语义) |

[迭代燃尽](../../internal/data/query/workitem/burndown.go)是 `workitem → insights` 的只读查询。工作项服务先按当前成员的历史行权限筛选 `sprint_scope_entries`，再在同一快照内读取这些工作项的 `metric_work_item_status_spans` 和项目的 `metric_status_span_progress`。[状态时段任务](../../internal/data/views/status_spans.go)仍由 `insights` 的 `views` 域维护，沿用创建、状态变化、流程迁移、类型变化、终止和恢复事件。授权范围见[服务数据库授权](architecture-guard.md#服务数据库授权)。

[组装入口](../../cmd/server/wire.go) 选用各层提供的 `ProviderSet`。Wire 在[生成代码](../../cmd/server/wire_gen.go) 中将仓储实现注入业务用例和 HTTP 适配器。源代码依赖方向为 `server → service → biz` 和 `data → biz`。业务用例通过仓储接口调用数据实现。同层读取依赖登记为单向契约。业务跨域写需要通过域命令，由上层协同事务和事件，不通过直接 SQL 越过写归属。业务副作用由领域命令在同一事务执行。数据库维护约束和登记的触发器。[SQL 所有权](architecture-guard.md#sql-所有权)说明外键、触发器和维护写入的检查范围。

## 计划与工作项的写入边界

`planning` 负责平台节假日。写入时按 `(region, year)` 锁定或创建日历头，再替换日期明细。初始化时由 [SeedBuiltinHolidayCalendars](../../internal/data/planning/holiday_calendar.go) 写入内置日历。租户工作日历查询使用调用方事务的快照，日历变更不自动重排已有计划。[HTTP](../../internal/service/planning/holiday_calendar.go) · [CLI](../../cmd/internal/cli/holidays.go) · [工作日历](../../internal/data/planning/work_calendar.go) · [排期回归](../../internal/server/holiday_calendar_integration_test.go)

`workitem` 负责工作项和节点执行台账。`planning` 负责 `tasks`、节点任务绑定、依赖和排期。创建工作项时由[用例](../../internal/biz/workitem/record_creation_usecase.go)协调事务，计划域在同一事务中[创建任务](../../internal/data/planning/workitem_hooks.go)和[修订节点绑定](../../internal/data/planning/record_node_tasks.go)。

`idempotency_keys` 通过事务内共享操作写入幂等收据。共享接口保留操作、成员或应用安装、项目与适用的工作项范围，收据与业务结果同事务提交。验收覆盖重复键、不同操作和主体的隔离，以及事务失败时收据回滚。 [工作项收据](../../internal/data/workitem/record_creation.go#L255) · [工时收据](../../internal/data/planning/work_time_entries.go#L422) · [收据约束](../../internal/data/schema/migrations/0001_baseline.sql#L2613)

查询层和 [数据库适配器](../../internal/data/db) 的依赖约束见[SQL 与平台依赖契约](architecture-guard.md#sql-与平台依赖契约)。
