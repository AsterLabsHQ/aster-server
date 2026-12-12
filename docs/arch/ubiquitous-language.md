# 统一术语

公共契约使用「工作项」，Go 包中的 `Record` 和 PostgreSQL 的 `records` 对应同一概念。

| 术语 | 含义和可核对的坐标 |
|---|---|
| 租户、空间、项目 | 租户是成员与数据隔离范围，空间承载组织与空间配置，项目承载运行中的工作项和项目定义。跨项目与跨空间动作仍在租户坐标内校验两端；一端可见性不会授权读另一端。 [项目与空间事实](../../internal/definitionkit/project.go#L3) · [跨空间锁](../../internal/domain/crossspace/worker.go#L60) |
| 用户、租户成员、应用安装 | `users` 是全局账户。成员是账户在租户中的位置及权限事实，安装是应用在租户中的授权实例。个人账号可以有多个成员身份，各自检查可见性。托管账号仅有归属组织的一个成员身份。安装的 token scope 和目标项目 grant 共同约束请求。 [主体类型](../../internal/authz/subject.go#L12) · [安装项目准入](../../internal/domain/workitem/access.go#L170) |
| 工作项类型、业务线、项目定义 | 类型描述字段、关联、权限和流程绑定，业务线可以影响创建表单或流转对象。模板是配置复用输入，项目的发布定义是运行中的选择来源，选中后由各项运行态持具体版本。 [定义读取](../../internal/domain/definition/project_definition.go#L46) · [业务线选流](../../internal/domain/planning/record_creation_cross_project_date_rules.go#L72) |
| 定义配置版本（Definition Config Revision） | `projects.current_config_revision` 指向发布版本，`project_config_revisions` 保存项目定义历史。草稿版本负责编辑并发，发布版本负责运行期引用。配置发布可选出新快照，存量工作项的固定流程只在相应迁移后改变。 [定义配置](../../internal/domain/definition/project_definition.go#L148) · [固定流程读取](../../internal/domain/workitem/record_batch_node_action.go#L939) |
| 工作项固定流程（Pinned Flow） | 工作项持 `type_id`、`flow_key` 和 `flow_config_revision`，与项目坐标共同选出 `project_record_flows.snapshot`。状态分类、节点选项、交付物与门禁依赖此快照。读者权限同时依赖当前的可用授权事实。 [固定版本用于门禁](../../internal/domain/review/gates.go#L18) · [固定版本用于搜索](../../internal/query/search/records_sql.go) |
| 流程迁移代际（Migration Generation / Workflow Epoch） | 同一工作项被迁到另一套流程后，运行代际的区分依据来自工作项流程迁移台账。评审问题保留原始 `source_workflow_epoch`，迁移时按显式对应规则变更 `gate_workflow_epoch`、门禁节点与起始轮次。源信息用于来历，门禁信息用于当前执行。 [代际门禁](../../internal/domain/review/gates.go#L14) · [问题坐标](../../internal/domain/review/issues.go#L20) |
| 节点轮次（Node Attempt） | 工作项固定流程中的一次节点进入和处理记录，有 `node_id`、`attempt`、状态、确认和结论等。回退后重访同一节点可以形成新的轮次。接收节点动作先要求目标轮次和操作专用修订有效。 [台账加载](../../internal/domain/workitem/record_batch_node_action.go#L336) · [动作准入](../../internal/domain/workitem/record_batch_node_action.go#L354) |
| 工作项修订与节点动作修订 | 内部 `records.revision` 用于存储排序和事务写回、审计归因。`WorkItemRevision` 是调用方的工作项更新令牌。`RecordNodeRevision` 根据用途、主体可见政策事实、固定流程、轮次、字段/角色时钟等计算。各修订只对其操作和对象范围有效。 [工作项对外修订](../../internal/domain/workitem/access.go#L869) · [节点修订](../../internal/domain/workitem/record_batch_node_action.go#L939) |
| 计划修订（Plan Revision）与调用者修订（Caller Revision） | 已发布排期使用计划设置的 `PlanRevision` 作为持久化顺序；草稿内部 revision 管编辑/发布先后，`RecordPlanDraftRevision` 绑定主体和可见草稿事实，避免隐含编辑改变读者比较结果。`previewHash` 另绑定请求和锁内重算的输入，提交使用各自命令所需的版本。 [发布计划设置](../../internal/domain/planning/record_plan_schedule.go#L13) · [草稿可见修订](../../internal/domain/planning/record_plan_draft_revision.go#L11) · [发布比较](../../internal/domain/planning/record_plan_draft.go#L228) |
| 授权代际（Authorization Generation） | 应用项目 grant 的 `authorization_id` 标识持久授权资历。撤权和重新授予形成另一代，订阅/游标绑定原代际。成员意图另保存该命令需要的成员 fence 和配置修订，由 worker 重新校验。权限点、稳定授权代际与可见内容修订各有自己的比较范围。 [授权标识](../../internal/platform/schema/migrations/0001_baseline.sql#L1534) · [订阅游标作用域](../../internal/domain/openplatform/event_subscription_cursor.go#L70) · [成员意图](../../internal/domain/workitem/node_intents.go#L115) |
| 评审要素、评审问题、门禁 | 要素是本轮评审所需的交付和结论；问题是有自身状态和工作项类型的子工作项；门禁是节点完成前检查的条件。完成要素、要素通过和阻断问题关闭分别判断。 [完成要求](../../internal/domain/workitem/record_node_runtime.go#L710) · [问题闭合](../../internal/domain/review/gates.go#L18) |
| 发生时快照、投递时复核 | 领域事务追加的客户安全载荷封顶事件可披露事实；补拉、Webhook 投递再以当前授权、作用域与投影约束实际受众。发生时未允许的细节不会因日后权限增加而补出。内部 `audit_events.details/private_changes` 支持内部调查和权限内历史投影。 [快照生成](../../internal/eventkit/outbox.go#L47) · [补拉投影](../../internal/domain/openplatform/event_subscription_feed.go#L42) |
| 事件 ID、命令收据、消费水位、查询游标 | 事件 ID 是去重键。命令收据表示特定动作的已处理结果，含原命令作用域、原因或版本。消费水位推进已处理事件范围，查询游标保存结果排序锚点。项目出箱位置、relay 序号、Kafka offset 和页面坐标使用不同顺序约束。 [顺序与恢复](lock-and-cursor-map.md#水位排序锚点及恢复语义) |
| 系统归因与自动化因果 | actor 记录真正执行者，例如成员、安装、自动化运行和跨空间任务。因果证明保留会触发系统后续动作的自动化来源，不会改变执行身份。自动化消费用两类坐标过滤直接和衍生副作用。 [归因](../../internal/usecase/projectevents/attribution.go#L17) · [事务内因果](../../internal/automationkit/context.go#L49) · [防环](../../internal/domain/automation/worker.go#L15) |
