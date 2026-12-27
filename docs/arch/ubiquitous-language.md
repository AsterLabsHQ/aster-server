# 统一术语

公共契约使用「工作项」，Go 包中的 `Record` 和 PostgreSQL 的 `records` 对应同一概念。

| 术语 | 含义和可核对的坐标 |
|---|---|
| 租户、空间、项目 | 租户是成员与数据隔离范围，空间承载组织与空间配置，项目承载运行中的工作项和项目定义。跨项目与跨空间动作仍在租户坐标内校验两端；一端可见性不会授权读另一端。 [项目与空间事实](../../internal/biz/definition/model/project.go#L3) · [跨空间锁](../../internal/data/crossspace/worker.go#L32) |
| 用户、租户成员、应用安装 | `users` 是全局账户。成员是账户在租户中的位置及权限事实，安装是应用在租户中的授权实例。个人账号可以有多个成员身份，各自检查可见性。托管账号仅有归属组织的一个成员身份。安装的 token scope 和目标项目 grant 共同约束请求。 [主体类型](../../internal/biz/authz/subject.go#L12) · [安装项目准入](../../internal/data/workitem/access.go#L159) |
| 工作项类型、业务线、项目定义 | 类型描述字段、关联、权限和流程绑定，业务线可以影响创建表单或流转对象。模板是配置复用输入，项目的发布定义是运行中的选择来源，选中后由各项运行态持具体版本。 [定义读取](../../internal/data/definition/project_definition.go#L44) · [业务线选流](../../internal/data/planning/record_creation_cross_project_date_rules.go#L134) |
| 定义配置版本（Definition Config Revision） | `projects.current_config_revision` 指向发布版本，`project_config_revisions` 保存项目定义历史。草稿版本负责编辑并发，发布版本负责运行期引用。配置发布可选出新快照，存量工作项的固定流程只在相应迁移后改变。 [定义配置](../../internal/data/definition/project_definition.go#L163) · [固定流程读取](../../internal/data/workitem/record_batch_node_action.go#L353) |
| 工作项固定流程（Pinned Flow） | 工作项持 `type_id`、`flow_key` 和 `flow_config_revision`，与项目坐标共同选出 `project_record_flows.snapshot`。状态分类、节点选项、交付物与门禁依赖此快照。读者权限同时依赖当前的可用授权事实。 [固定版本用于门禁](../../internal/data/review/gates.go#L20) · [固定版本用于搜索](../../internal/data/query/search/records_sql.go) |
| 流程迁移代际（Migration Generation / Workflow Epoch） | 同一工作项被迁到另一套流程后，运行代际的区分依据来自工作项流程迁移台账。评审问题保留原始 `source_workflow_epoch`，迁移时按显式对应规则变更 `gate_workflow_epoch`、门禁节点与起始轮次。源信息用于来历，门禁信息用于当前执行。 [代际门禁](../../internal/data/review/gates.go#L16) · [问题坐标](../../internal/data/review/issues.go#L22) |
| 节点轮次（Node Attempt） | 工作项固定流程中的一次节点进入和处理记录，有 `node_id`、`attempt`、状态、确认和结论等。回退后重访同一节点可以形成新的轮次。接收节点动作先要求目标轮次和操作专用修订有效。 [台账加载](../../internal/data/workitem/record_batch_node_action.go#L371) · [动作准入](../../internal/data/workitem/record_batch_node_action.go#L456) |
| 工作项修订与节点动作修订 | 内部 `records.revision` 用于存储排序和事务写回、审计归因。`WorkItemRevision` 是调用方的工作项更新令牌。`RecordNodeRevision` 根据用途、主体可见政策事实、固定流程、轮次、字段/角色时钟等计算。各修订只对其操作和对象范围有效。 [工作项对外修订](../../internal/data/workitem/access.go#L1067) · [节点修订](../../internal/data/workitem/record_batch_node_action.go#L927) |
| 计划修订（Plan Revision）与调用者修订（Caller Revision） | 已发布排期使用计划设置的 `PlanRevision` 作为持久化顺序；草稿内部 revision 管编辑/发布先后，`RecordPlanDraftRevision` 绑定主体和可见草稿事实，避免隐含编辑改变读者比较结果。`previewHash` 另绑定请求和锁内重算的输入，提交使用各自命令所需的版本。 [发布计划设置](../../internal/data/planning/record_plan_settings.go#L259) · [草稿可见修订](../../internal/data/planning/record_plan_draft_revision.go) · [发布比较](../../internal/data/planning/scheduling.go#L32) |
| 授权代际（Authorization Generation） | 应用项目 grant 的 `authorization_id` 标识持久授权资历。撤权和重新授予形成另一代，订阅/游标绑定原代际。成员意图另保存该命令需要的成员 fence 和配置修订，由 worker 重新校验。权限点、稳定授权代际与可见内容修订各有自己的比较范围。 [授权标识](../../internal/data/schema/migrations/0001_baseline.sql#L1401) · [订阅游标作用域](../../internal/data/openplatform/event_subscription_cursor.go#L71) · [成员意图](../../internal/data/workitem/record_batch_node_action.go#L657) |
| 评审要素、评审问题、门禁 | 要素是本轮评审所需的交付和结论；问题是有自身状态和工作项类型的子工作项；门禁是节点完成前检查的条件。完成要素、要素通过和阻断问题关闭分别判断。 [完成要求](../../internal/data/workitem/record_node_runtime.go#L858) · [问题闭合](../../internal/data/review/gates.go#L20) |
| 终止与冻结 | 终止表示工作项不再继续，但保留在列表和统计中，可以恢复。冻结表示暂时禁止修改。两者都不改变流程状态，也不同于归档和删除。`records.terminated_at` 与 `frozen_at` 记录当前事实。 [生命周期](../../internal/data/workitem/record_lifecycle.go) |
| 迭代（Sprint） | 在项目定义中标记了 `sprint` 的工作项类型。迭代本身是工作项，成员工作项通过指定的关联加入。开始时记录范围，完成时冻结范围。 [范围维护](../../internal/data/workitem/sprint_scope.go) · [迭代报告](../../internal/data/query/workitem/sprints.go) |
| 迭代燃尽（Sprint Burndown） | 承诺数取开迭时可见的工作项数。按空间自然日统计，每次移入、移出分别计数，初始范围不计为移入。日末剩余数等于范围内件数减去已完成和已终止件数。当天取当前分类，结迭日取冻结分类。历史缺失时保留范围和进出数，省略无法确定的分类计数。 [逐日统计](../../internal/biz/query/workitem/burndown.go) |
| 手动顺序（Rank） | 工作项在项目列表中的人工排序键，由移动命令写入，不改变工作项修订。 [顺序](../../internal/data/workitem/record_rank.go) |
| 状态时段（Status Span） | 工作项处于一个状态的起止时间，由任务从审计事件推导，供累积流图、周期统计和迭代燃尽使用，不作为流程事实。终止时关闭时段，恢复时另起时段。 [时段](../../internal/data/views/status_spans.go) |
| 登录服务与登录策略 | 登录服务（Identity Connection）是组织接入的外部身份提供方。登录策略决定组织是否强制使用它。外部身份绑定到已有账号，不替代租户成员。 [组织登录](../../internal/data/identity/connection_sign_in.go) |
| 发生时快照、投递时复核 | 业务事务将事件发生时可以公开的信封和数据保存在 `event_outbox.customer_payload`。空值表示事件仅供内部使用。补拉、Webhook 和自动化按当前作用域和权限排除事件、移除引用或缩小字段集合。日后放宽权限无法补出快照中缺失的数据。 [快照生成](../../internal/biz/event/snapshot.go) · [当前权限](../../internal/data/openplatform/access.go) · [字段裁剪](../../internal/biz/event/access.go) |
| 事件 ID、命令收据、消费水位、查询游标 | 补拉按事件 ID 去重，Webhook 接收方按投递 ID（`webhook-id`）去重。命令收据表示特定动作的已处理结果，含原命令作用域、原因或版本。消费水位推进已处理事件范围，查询游标保存结果排序锚点。项目出箱位置、业务事件提交序号、消息流序号、Kafka 分区位移和页面坐标使用不同顺序约束。 [顺序与恢复](lock-and-cursor-map.md#水位排序锚点及恢复语义) |
| 系统归因与自动化因果 | actor 记录真正执行者，例如成员、安装、自动化运行和跨空间任务。因果证明保留会触发系统后续动作的自动化来源，不会改变执行身份。自动化消费用两类坐标过滤直接和衍生副作用。 [归因](../../internal/data/projectevents/attribution.go) · [事务内因果](../../internal/data/tx/automation/context.go) · [防环](../../internal/data/automation/worker.go) |
