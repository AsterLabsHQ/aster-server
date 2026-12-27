# 项目管理领域事件 v1

业务写入、审计记录和 `event_outbox` 在同一个 PostgreSQL 事务提交。空间事件写入 `space_event_outbox`。提交前按租户和作用域锁定 `event_log_streams`，为每个事件在 `event_log_positions` 登记流内提交序号。事务回滚同时撤销事件和序号。创建工作项的幂等重试、重复建立同一关系以及没有实际变化的更新复用已有结果。

Webhook 入队、订阅补拉、自动化、状态时段计算、迭代燃尽和变更流都按[业务事件日志](../docs/arch/lock-and-cursor-map.md#水位排序锚点及恢复语义)的提交序号读取。项目事件的[客户快照](../internal/biz/event/snapshot.go)在写入时计算，与内部事件同存于 `event_outbox`。缺少公开依据时 `customer_payload` 为空，补拉、Webhook 和自动化跳过该事件。

内部事件信封包含 `event_id`、`type`、`schema_version`、`occurred_at`、`tenant_id`、`project_id`、`resource` 和 `data`。内部资源信息包含 `type`、`id` 和可用时的 `revision`。事件通过 `actor` 标识操作者。成员操作者使用 `{kind: member, memberId}`，应用操作者使用 `{kind: application, applicationId, installationId}`。

工作项资源及载荷中的工作项、任务、所有者与关联端点使用规范小写 UUIDv7，与工作项 OpenAPI 返回的 ID 相同。普通关联事件以 `record_link` 标识关系边，可从 `data.sourceId` 和 `data.targetId` 定位两端工作项。`resource.id` 随资源类型确定，内部事件消费者按 `event_id` 对重投去重。 [OpenAPI](./openapi.yaml)

一次流转自动归档时，`work_item.status_changed` 先于 `work_item.archived` 写入，同属一个工作项修订及事务。两个事件各有独立的事件 ID。流转或归档约束阻止提交时，两条事件均不产生。

跨项目移动在目标项目写入 `work_item.created`，在来源项目写入 `work_item.terminated`，两者与移动记录、幂等回执同事务提交。目标项目的内部创建事件包含 `origin: "move"`，客户订阅省略该字段。来源项目的终止事件包含 `reasonId: "moved"`。两端事件均不包含对方的项目和工作项标识。复制评论不触发新评论或提及事件，幂等重试不重复发件。

批量归档和恢复按工作项分别写入 `work_item.archived` 或 `work_item.restored`，事件顺序与通过预检的依赖顺序一致。整批状态、审计和 outbox 同一事务提交。已处于目标状态的行跳过直接归档或恢复事件，成功请求的幂等重试复用回执。

批量删除和回收站恢复按实际执行顺序分别写入每条工作项的 `work_item.deleted` 或 `work_item.recovered`。公开快照沿用单条命令的可见性规则。状态、审计、outbox 和幂等回执在同一事务提交。

批量状态流转沿用单条命令的 `work_item.status_changed`，进入自动归档状态时还写入 `work_item.archived`。表单字段按既有工作项变更和私密审计规则处理。批次内所有工作项及其审计和 outbox 同事务提交，失败批次没有此次事件。幂等重试读取原回执。

批量节点确认和退回为每条工作项写入实际发生的节点和状态事件，沿用下表的事件类型。批次及其联动的工作项变更、审计和 outbox 同事务提交。只有后继轮次实际启动才写入 `work_item.node_activated`。客户事件携带相关节点轮次，表单答案和退回原因保存在受权限保护的记录及历史中。幂等重试读取原回执。

单条会签的 `202` 回执表示已受理。系统按工作项、节点、轮次和提交人保存待会签意见，并单独管理有时限的执行租约和重试。等待期间，意见保持私密，客户订阅收不到此次确认事件。待会签意见在当前轮次内有效。权限变化、负责人移除或节点退回导致意见失效时，只向原提交人发送 `node_consent_revoked` 个人通知。通知不含工作项链接或意见内容。

| type | 提交条件 | data |
|---|---|---|
| `work_item.created` | 创建工作项或任务 | `typeId`、`ownerId`、`assigneeIds`，已设置时包含 `status`、`statusCategory`、`schedule`、`businessLineId`、`displayCode`。类型绑定命名工作流时包含 `workflowId`，未绑定时省略。由批量导入创建时额外包含 `origin: "import"` 和 `importId` |
| `work_item.import_completed` | 批量导入任务执行结束（成功、部分成功、失败或已取消） | 创建和更新都返回 `importId`、`mode`（`create` 或 `update`）、`typeId`、`status`、`totalRows`、`createdRows`、`updatedRows`、`unchangedRows`、`failedRows`、`skippedRows`。各项计数为 0 时也返回。资源类型为 `record_import`，资源 ID 为导入会话 UUIDv7。仅当目标工作项类型对项目全员可见且无读权限组限制时向客户应用公开 |
| `work_item.business_line_changed` | 工作项改选或清空业务线 | `previousBusinessLineId`、`businessLineId`。两者均在正文中，未分配一侧为 `null`。按工作项事件权限向客户应用公开 |
| `work_item.updated` | 名称或自定义字段变化 | `titleChanged`、`fieldIds`。由批量导入更新时另含 `origin: "import"` 和 `importId` |
| `work_item.archived` | 直接归档活跃工作项，或流转进入配置为自动归档的状态 | `archivedAt` |
| `work_item.restored` | 归档工作项恢复活跃 | `previousArchivedAt` |
| `work_item.status_changed` | 状态变化 | `previousStatus`、`status`，可解析流程状态分类时包含 `statusCategory` |
| `work_item.roles_changed` | 实例角色指派变化，包括从节点修改指定联动角色的人选 | `roleIds`。客户订阅按工作项可见权限接收变更角色 ID。成员明细由工作项接口按权限返回 |
| `work_item.role_appearance_changed` | 活跃工作项启用或停用流程角色 | `activatedRoleIds`、`deactivatedRoleIds`。两项均为数组，随工作项修订提交，客户应用按工作项可见权限订阅 |
| `work_item.node_activated` | 有效节点轮次实际进入进行中，包括前置完成或依赖变更后自动激活。跨项目后台唤醒产生的事件在内部以系统身份记录，客户投影省略操作者 | `nodeId`、`attempt`、`workflowId` |
| `work_item.node_confirmed` | 本轮负责人确认实际写入，或已提交的个人结论实际修改 | `nodeId`、`attempt`、`workflowId`、`completed`。配置了完成结论的节点附带个人结论 `conclusionId`；修改已提交的结论时包含 `conclusionRevised: true`；整体结论未通过而节点保持进行中时包含 `conclusionBlocked: true`。完成意见正文留在受限的节点和工作项历史中 |
| `work_item.node_completed` | 人工确认规则、跨空间联动或交付物自动完成条件满足时 | `nodeId`、`attempt`、`workflowId`、`selectedSuccessorIds`。业务线授权完成时包含 `confirmationOverridden: true`。必需交付物触发时包含 `completionTrigger: "deliverables"`，系统身份在内部审计中可查。配置了完成结论的节点附带整体结论 `conclusionId`、`conclusionOutcome`（`passed`、`failed`、`neutral`）和 `conclusionSource`（`single`、`rule`、`independent`、`override`） |
| `work_item.node_confirmation_overridden` | 业务线授权完成节点的内部审计 | 节点、轮次、流程、业务线和授权角色。原因进入内部历史。客户订阅使用 `work_item.node_completed` |
| `work_item.type_changed` | 工作项变更类型 | `previousTypeId`、`typeId`、`previousStatus`、`status`、`statusCategory`、`fieldIds`、`droppedFieldIds`。原类型绑定命名工作流时包含 `previousWorkflowId`，目标类型绑定命名工作流时包含 `workflowId` |
| `work_item.review_element_added`、`work_item.review_element_trimmed`、`work_item.review_issue_raised` | 补充或裁剪评审要素、提出评审问题 | `workflowId`、`nodeId` 和对应的 `deliverableId` 或 `issueRecordId` |
| `work_item.workflow_migrated` | 工作项显式升级流程 | `previousStatus`、`status`，目标类型绑定命名工作流时包含 `workflowId`，可解析流程状态分类时包含 `statusCategory` |
| `work_item.node_returned` | 活动节点退回至允许的上游节点 | `nodeId`、`attempt`、`workflowId`、`targetNodeId`、`targetAttempt`。业务线授权退回时包含 `delegated: true`。实际启动以 `work_item.node_activated` 为准 |
| `work_item.node_assignees_changed` | 更新独立分配的节点负责人。默认规则可在创建时初始化名单，或在依赖项变化时补填仍为空的名单 | 客户订阅包含 `nodeId` 和 `workflowId`。成员明细进入内部审计。跨空间字段联动触发的补填在内部沿用该次联动的系统身份，客户投影省略操作者 |
| `work_item.node_confirmations_revoked` | 节点指派、流程角色或项目权限变更使活动轮次中的确认失效 | `attempts`，每项含 `nodeId`、`attempt` |
| `work_item.schedule_changed` | 开始日期、截止日期或预计分钟数变化 | `previousSchedule`、`schedule`，未排期用 `null`。由批量导入更新时另含 `origin: "import"` 和 `importId` |
| `work_item.assignees_changed` | 已存在工作项或任务的负责人集合变化 | 内部审计记录 `previousAssigneeIds`、`assigneeIds`，由批量导入更新时另含 `origin: "import"` 和 `importId`。自动化和公开订阅按工作项可见性处理，公开事件的 `data` 为对象 `{}` |
| `work_item.followed`、`work_item.unfollowed` | 成员本人或项目管理员实际增删工作项关注关系 | 内部审计记录关注人 `memberId`，公开订阅按工作项可见性输出工作项资源，`data` 为空对象 |
| `work_item.linked` | 新增普通业务关系 | `relationId`、`sourceId`、`targetId` |
| `work_item.unlinked` | 移除普通业务关系 | `relationId`、`sourceId`、`targetId` |
| `work_item.development_link_added`、`work_item.development_link_updated`、`work_item.development_link_removed` | 工作项新增、更新或移除分支、提交或合并请求 | `recordId`、`kind`、`url`。资源类型为 `record_development_link`，仅供内部审计及 outbox 使用 |
| `work_item.deleted` | 有删除权限的成员将工作项移入回收站 | `deletedAt` 和工作项 ID，符合应用可见条件时可订阅 |
| `work_item.recovered` | 有恢复权限的成员从回收站恢复工作项 | `previousDeletedAt` 和工作项 ID，符合应用可见条件时可订阅 |
| `work_item.comment_created`、`work_item.comment_updated`、`work_item.comment_deleted` | 有权限的成员创建、修改或删除工作项评论或回复。附件变动计入评论修订，表情变动不产生事件 | `recordId` 和 `commentId`。信封的资源类型为 `record_comment`，修订对应评论。进入内部审计和 outbox，正文通过有权限的评论 API 查询 |
| `work_item.comment_mentioned` | 新建或编辑评论时有新增的成员提及关系 | 内部审计记录评论 ID、修订及新增的成员 ID。公开订阅使用可见工作项，`data` 为空对象。工作项历史省略提及名单 |
| `project.created` | 从空白定义或复制模板发布版本创建项目 | `spaceId`、`templateId`。自定义模板记录实际复制的 `templateRevision`。显式选择部分模板内容时记录 `templateParts`，生成示例时记录 `includeSampleData: true`，替换权限组时记录 `permissionGroupMappingCount`。 |
| `project.settings_updated` | 项目或空间管理员修改项目名称或访问申请开关。仅改名时省略 `accessRequestsEnabled`，开关保持原值 | `changedFields`。资源为 `project_settings`，供内部审计及 outbox 使用，变更前后的值保存在项目配置审计 |
| `project.config_published` | 发布包含工作项类型、模块、关系或工作流的项目配置修订 | `revision` |
| `project.record_preset_created` | 创建工作项预设 | `presetId`、`typeId`、`name`，仅供内部审计及 outbox 使用 |
| `project.record_preset_updated` | 预设内容实际发生变化 | `presetId`、`typeId`、`name`，仅供内部审计及 outbox 使用 |
| `project.record_preset_deleted` | 成员删除工作项预设 | `presetId`、`typeId`、`name`，仅供内部审计及 outbox 使用 |
| `project.role_default_bindings_updated` | 项目管理员保存变化后的默认人员映射 | `revision`、`bindingKeys`。供内部 outbox 使用 |
| `project.cross_space_field_bindings_updated` | 项目管理员更新跨空间字段映射或候选范围，或采用新定义时清理已移除字段的映射。替换请求和响应中的每条绑定均包含 `candidateScope`，`{}` 表示无限制 | `revision`。供内部 outbox 使用 |
| `project.cross_project_date_rule_bindings_updated` | 项目管理员改动跨项目日期规则默认绑定 | `revision`、`bindingCount`，供内部 outbox 使用 |
| `project.template_created` | 从已发布的配置保存模板，事件归属来源项目 | `templateId`、`configRevision`，空间模板附带 `spaceId` 和版本来源 |
| `project.access_request_submitted`、`project.access_request_decided`、`project.access_request_withdrawn`、`project.access_request_closed` | 提交、审批、撤回申请，或通过其他途径加入项目时关闭申请 | 资源为 `project_access_request`，含申请 ID 和修订。数据只有 `status`，仅用于内部审计和 outbox。项目或空间回收时批量关闭申请，沿用回收事件 |
| `project.member_added` | 组织成员加入项目 | `memberId`、`role` |
| `project.member_role_changed` | 成员的项目角色变化 | `memberId`、`previousRole`、`role` |
| `project.member_removed` | 成员移出项目 | `memberId`、`previousRole` |
| `project.view_created` | 保存共享视图 | `viewId`，供内部审计及 outbox 使用 |
| `project.view_updated` | 共享视图设置、固定清单或授权实际发生变化。编辑 `board` 模式的视图需提交 `board` 对象。受限编辑者原样提交可见设置，无可见设置时提交 `{}` | `viewId`，供内部审计及 outbox 使用。名单通过受控 API 读取 |
| `project.view_deleted` | 删除共享视图 | `viewId`，供内部审计及 outbox 使用 |
| `project.view_restored` | 从回收站恢复共享视图 | `viewId`，供内部审计及 outbox 使用 |
| `task_template.applied` | 按已发布任务模板创建整批子任务并提交配置的节点归属和依赖 | `parentId`、`templateId`、`taskIds`、`configRevision`。自动排期附带 `calendarRevision` 和 `scheduleDirection` |
| `work_item.plan_updated` | 保存工作项的节点排期、里程碑或实例日期规则 | `planRevision`、`recordRevision`。资源类型是 `work_item_plan`，资源 ID 为根工作项 ID。进入内部审计及 outbox |
| `work_item.plan_baseline_created`、`work_item.plan_baseline_deleted` | 创建或删除工作项计划基线 | `baselineId`。资源为对应工作项及其修订，正文仅包含基线 ID，符合可见性条件时可订阅 |
| `work_item.node_personal_plan_updated` | 修改节点的排期方式、保存或清除自己的排期 | 内部审计及 outbox 记录节点、个人排期修订和工作项修订。个人日期、工时和成员明细通过有权限的计划接口读取。该事件不进入客户订阅 |
| `work_item.task_node_changed` | 新建节点任务、移动或清除任务的节点归属 | 内部审计及 outbox 记录父工作项、来源和目标节点、固定流程版本及最近一次流程迁移修订。资源为任务及其修订。该事件不进入客户订阅 |
| `work_item.task_dependencies_updated` | 在工作项计划表增改或移除任务依赖，含设置日期联动 | `setCount`、`removeCount`、`recordRevision`。资源为修订后的任务，进入内部审计及 outbox |
| `work_item.plan_activity_dependencies_updated` | 在计划表增改或移除涉及流程节点的依赖，含设置日期联动 | `setCount`、`removeCount`、`recordRevision`。资源为目标活动所属的工作项，进入内部审计及 outbox |
| `work_item.cross_project_plan_dependency_updated` | 增改或移除跨项目流转依赖 | `operation`、`kind`。目标活动所属的工作项及其新修订进入目标项目内部审计及 outbox |
| `work_item.cross_project_plan_date_rule_updated` | 增改、移除或从流程预设创建跨项目日期规则 | `operation`、`sourceDate`、`targetDate`、`offsetWorkdays`。移除时记录原偏移。预设应用按实际新增的规则发出事件，同一目标工作项在整批应用中只增加一次修订。目标及其新修订进入目标项目内部审计及 outbox |

排期使用日期字符串和整数分钟，归档时间使用 RFC 3339。归档与恢复各自增加工作项修订号。项目成员可查询工作项活动历史并查看审计中保存的标题和字段前后值。事件载荷继续使用上表的变更标记和字段 ID。关系操作只有一个事件，两端工作项的活动历史都能读取该事件。`project_member` 资源的 ID 是租户成员 ID，配合 `tenant_id`、`project_id` 定位具体成员关系。

公式结果按请求身份读取，不作为业务写入产生变更事件。来源字段的修改按原有规则进入审计与 `work_item.updated`，采用新版公式仍使用对应的配置版本事件。客户端通过工作项读取或查询取得当前有权看到的结果。

角色停用和人员清除在同一工作项修订提交。成员仍通过其他角色有确认资格时，其活动节点确认保留。撤销活动确认时在同一事务发出 `work_item.node_confirmations_revoked`。角色启停公开事件只携带角色 ID。

项目创建时保存首个项目配置修订。使用模板时，同一事务复制所选版本的配置。相同幂等键和参数只在首次成功时写入创建事件。

从项目直接另存并发布首版时，来源项目记录 `project.template_created`。每次模板发布由模板所属空间记录 `space.project_template_published`。重试同一草稿修订沿用已发布版本和事件。客户订阅事件以公开目录为准。

从项目定义历史版本恢复为草稿时写入内部事件 `project.definition_draft_restored`。资源类型为 `project_definition_draft`，资源 ID 为项目 ID。数据包含历史来源 `sourceDefinitionRevision`、新 `draftRevision` 和当前 `baseProjectRevision`。草稿与审计和 outbox 同事务提交。通过普通发布流程提交后，发布审计附带 `restoredFromRevision`，客户从 `project.config_published` 读取配置 `revision`。 [项目定义版本历史](../internal/data/definition/project_definition_restore.go)

批量编辑在一个事务内针对每个实际变更的工作项写入普通的字段、指派或排期事件。整批提交失败时事件随记录回滚。同一幂等键重试并返回原结果时，事件沿用首次提交。CSV 导出采用只读事务。

启用模板示例时，示例工作项和关系产生常规的创建与关联事件。项目创建事件在同一事务内先入队，任何示例写入失败时事务整体回滚。

节点轮次由工作项 ID、节点 ID 和轮次号定位。会签达到完成条件并通过复核后，生效的确认按提交人分别写入审计和 outbox。最后一票可在同一次修订中产生节点完成、后继节点到达和工作项状态变化。退回后的新轮次产生独立到达事件。工作项历史按项目成员访问权限提供退回原因与表单变更，outbox 提供流程、轮次和变更标识。

工作项流程和节点事件使用其固定流程。项目配置发布通过 `project.config_published` 告知客户当前 `revision`。

预设变更不产生工作项通知。发布项目配置时移除类型会同时清理对应预设，沿用配置发布事件。使用预设创建工作项仍按普通创建流程发件。

共享视图事件通过资源修订号追踪变更，事件仅包含视图 ID。个人视图的内容和变更只供本人使用。套用任务模板时，每条任务产生自己的 `work_item.created` 事件，批次事件、依赖和任务在同一事务写入，等价重试沿用原批次。

创建父工作项时同时套用任务模板，父项的 `work_item.created`、各子任务的创建事件和内部 `task_template.applied` 一起提交。批次失败时整笔回滚。客户订阅按现有工作项可见权限获取创建事件，子任务实例值可通过授权的工作项读取接口获取。

模板配置了初始关联时，`work_item.linked` 同批提交。全部子任务的创建事件排在本批次的关联事件之前，`task_template.applied` 记录在关联事件之后。事件的客户投影使用已写入的整批关联及当前项目授权。

模板生成时按父角色解析的人员进入子任务创建审计，选定流程进入工作项创建事件。内部批次记录的 `configRevision` 指向包含模板角色和流程引用的配置修订。重试使用原批次。

模块排序、隐藏和默认视图绑定随项目配置修订一并提交。共享视图设置、授权或固定清单发生变化时，`project.view_updated` 记录该视图的修订，内部消费者可据此重新读取视图。客户订阅通过 `project.config_published` 获取公开的项目配置发布信号。

同一次更新可能形成多个事件。它们可共享一条业务记录的内部修订号，各有独立的 `event_id`。普通更新可以共享项目行锁。事务提交前锁定对应的项目事件流，按写入顺序分配 `stream_sequence`，以此确定项目内的提交顺序。Outbox 的 `position` 用于定位原始行，不能用于推断提交顺序。订阅按项目内顺序补拉，补拉消费按 `event_id` 去重。Webhook 可能重复或乱序到达，接收端必须按投递 ID（`webhook-id`）去重。收到工作项变更信号后，按当前授权读取所需的工作项状态。

应用从信封读取并校验事件版本。对外事件先经订阅及最新权限校验，再投影到公开契约。授权与补拉见[客户订阅的公开事件](#客户订阅的公开事件)，签名见[Webhook 投递与去重](#webhook-投递与去重)。

自动化规则和模板的 `actions` 按执行顺序保存 1 至 10 个动作。定时指标摘要规则只有一个 `send_metric_digest` 动作。规则和模板均保存 `conditionMatch`（`all` 或 `any`）。每个条件保存 `operator`，需要比较值的操作符通过 `value` 取得操作数。

状态转换动作和集合的状态筛选必须与工作项类型的工作流绑定一致。类型绑定命名工作流时必填 `workflowId`，未绑定时省略该字段，使用默认流程。空字符串和 `null` 均无效。状态停留使用 `statusId`，可用 `workflowId` 限定流程。节点停留和节点日期触发器通过 `nodeIds` 限定节点，节点激活和完成事件通过 `nodeId` 限定单个节点。

自动化以项目应用安装身份写入业务事件。设置应用项目授权时须同时提交 `role` 和布尔值 `automationAssign`，仅 `editor` 可以获得自动化指派权限。内部记录的 `actor.automationRunId` 指向执行回执，工作项历史也可读取该运行标识。公开订阅使用既有应用操作者投影。自动化规则只消费其他来源的合格工作项事件，业务动作继续对外分发。

`automation.template_activated` 记录项目管理员首次启用模板规则，资源是 `automation_rule` 及其首个修订。内部数据包含 `presetId`、`projectConfigRevision` 和 `installationId`。应用绑定、规则首版、审计和 outbox 同事务提交。同一应用重试沿用现有绑定和当前规则版本。客户订阅使用公开事件目录，规则执行产生的合格业务事件照常投递。

`automation.rule_created`、`automation.rule_updated` 和 `automation.rule_paused` 分别记录规则创建、更新和从启用切换为暂停。资源是本项目的 `automation_rule` 和新修订，内部数据包含 `revision`、`enabled`、`projectConfigRevision`，已有前序版本时包含 `previousRevision`。规则修订、审计及现有内部 outbox 同事务提交。暂停仅在状态实际变化时写事件，重复暂停返回原修订。当前项目管理员可在配置操作记录中读取这些版本和启用状态。三种事件属于内部配置审计，客户订阅使用公开事件目录。 [项目配置操作记录](../internal/data/definition/project_configuration_audit.go)

`automation.rule_deleted` 是项目管理员删除规则时产生的内部配置事件。资源修订号标识最后一版规则，`enabled` 为 `false`。删除标记、批次和待发渠道投递的取消、审计与内部 outbox 同事务提交。不可变规则修订和执行回执仍可按原规则标识查询。再次激活对应模板会创建新的规则，产生新的 `automation.template_activated` 事件。

事件触发规则启用时，以项目中已提交的最后一条客户可见事件位置初始化执行进度。后续只处理位于此位置之后、符合规则触发条件的可见事件。内部配置事件仍有自己的 outbox 位置。

自动化 `send_notification` 动作在运行事务内为每位合格收件人生成一条 `automation_work_item` 站内通知。自动化回执按现有运行目录读取，通知由收件人通过个人收件箱读取。执行时保存配置文案与工作项引用。工作项修订保持原样，公开事件目录沿用现有契约。 [自动化站内通知](../internal/data/notification/automation_inbox_writer.go)

向节点负责人发送通知时，定时运行沿用调度记录中的节点与轮次。节点完成运行沿用对应的 `work_item.node_completed` 事件 ID。试算可展示事件中的节点和轮次。来源轮次失效时，运行记录为跳过并提供 `automation_notification_source_node_mismatch`。收件箱沿用工作项通知格式。 [节点负责人](../internal/data/workitem/automation_notification.go)

集合调度发送站内通知时，每个匹配工作项沿用同一批次的运行回执。通知按运行和收件人去重，分页进度、回执和通知同事务提交。集合试算样本中的 `actionStatus` 表示当前可发送或跳过，跳过时提供 `reasonCode`。收件人通过个人收件箱读取通知。 [定时集合站内通知](../internal/data/automation/automation_collection.go)

## 事件通知的受众上限

**事件发生时确定的受众是该次通知的上限。** 产生通知的事务按当时的触发条件、成员身份和权限确定候选人。交付、重试和收件箱读取时，只能在原受众内按该类通知的当前权限收窄范围。即使以后改由后台任务异步逐人展开，也必须保留这一上限，不能按处理时的名单重新扩大受众。

例如，工作项变更时甲和乙符合关注通知条件。交付前乙失去该工作项的读取权限，丙才开始关注。此时只有甲可以收到这次变更通知。丙从之后符合条件的事件开始接收通知。

自动化动作在运行事务中产生自己的通知，按该次动作确定收件人。跨空间关联事件的客户订阅以事件事务保存的两端授权为上限，另按下文的授权代次规则复核。已经发到外部的副本由接收端管理。

## 客户订阅的公开事件

`GET /open/v1/event-types` 列出可订阅的类型和公开数据字段。客户快照保留原事件 ID、租户、项目、事件类型、发生时间、资源和允许公开的数据。成员操作者只返回种类，应用操作者返回应用和安装 ID。工作项资源只含类型和 ID。自动化核对动作是否过期时单独读取审计修订。原始自定义字段值、标题、排期、成员指派和退回原因通过对应的受控业务接口或审计查阅。

`project.config_published` 的公开数据为 `revision`。资源类型是 `project_config`，资源 ID 为项目 ID。应用使用项目授权和 `events:read` 获取信号，再用项目授权和 `work_items:read` 调用 `GET /open/v1/projects/{projectId}/record-schema` 刷新定义。客户端可用已读取的配置修订比较到达的信号。 配置发布修订由写入事务核对，读取信号只需满足当前范围和授权。

工作项类型启停沿用项目配置发布信号。应用刷新记录定义后，使用可读类型上的 `disabled` 控制新建入口。停用类型的现有工作项和关系仍按项目授权返回。

`work_item.linked` 和 `work_item.unlinked` 的公开数据为 `relationId`、`sourceId`、`targetId`。资源类型为 `record_link`，同一条关系边在建立和解除时使用同一个资源 ID。事件要求两端是应用可见的活动工作项，目标分类字段可公开读取。提交时生成的公开快照在补拉和推送时继续按当前权限过滤。收到信号后可读取当前关联。

单值关联替换在同一事务内依次产生旧边的 `work_item.unlinked` 和新边的 `work_item.linked`。补拉按项目内提交顺序返回符合权限条件的事件。Webhook 可能乱序，接收端可按事件重新读取该工作项的当前关联。

跨空间申请、接受和撤销分别产生内部 `project.cross_space_relation_proposed`、`project.cross_space_relation_accepted` 和 `project.cross_space_relation_revoked`，两端项目分别写入审计和 outbox。资源 `cross_space_relation` 带关系 ID 与修订，数据包含 `relationId`、`state`、`revision` 和 `initiatedHere`。

跨空间联动配置发生变化时，两端项目分别写入内部审计和 outbox。来源授权事件为 `project.cross_space_sync_grant_updated`，接收映射事件为 `project.cross_space_sync_rule_updated`。数据包含 `relationId`、`direction`、`revision`、`enabled` 和 `initiatedHere`。字段列表、映射和业务值遵循各自的读取权限。

跨空间字段联动写回目标工作项时，沿用客户事件 `work_item.updated`。客户投影只有目标项目中可读的变更字段标识，内部任务 ID、来源工作项和字段值留在私有链路。目标动态以系统身份记录变更，写入仍受当前字段权限和订阅投影限制。字段联动和基于事件的项目自动化互相排除生成的工作项变更，防止反向规则循环触发。

跨空间流程自动推进复用目标项目的客户事件 `work_item.status_changed`。公开数据仍为 `previousStatus` 与 `status`，内部任务 ID 和来源资源留在私有审计链路。流程授权及接收规则变更分别写入两端项目的内部审计和 outbox，公开订阅目录沿用现有工作项事件。[OpenAPI](./openapi.yaml)

跨空间节点同步的授权和接收规则变更分别使用 `project.cross_space_node_sync_grant_updated` 和 `project.cross_space_node_sync_rules_updated` 写入两端项目的内部审计和 outbox。事件只记录关系、方向、修订、启用状态和操作发起侧。节点映射与授权清单通过空间管理员接口查询。[OpenAPI](./openapi.yaml)

节点同步写回负责人时，独立指派发出 `work_item.node_assignees_changed`，联动角色发出 `work_item.roles_changed`。排期变更沿用内部 `work_item.plan_updated`。客户订阅使用目标工作项的现有权限过滤，数据只包含目标节点或角色标识，内部修订保留在审计和 outbox 中。执行回执的类型为 `node_sync`，内部任务和来源数据留在审计链路。[OpenAPI](./openapi.yaml)

自动节点完成复用目标项目的 `work_item.node_completed`。同一事务也记录由本轮完成产生的后继 `work_item.node_activated` 和实际发生的 `work_item.status_changed`。公开事件使用目标工作项和当前订阅权限。系统任务与来源信息留在审计链路，人工确认事件只在成员实际确认时产生。[OpenAPI](./openapi.yaml)

客户可订阅 `work_item.cross_space_linked` 和 `work_item.cross_space_unlinked`。资源类型是 `cross_space_link`，数据仅含 `relationId`、`sourceProjectId`、`sourceRecordId`、`targetProjectId` 和 `targetRecordId`。同一次关联操作在两端项目各产生一个独立的 `event_id`，共享同一关联资源 ID。每端订阅按各自项目的顺序补拉。重复提交同一条已有边沿用原记录。空间授权撤销记录项目内部事件。[OpenAPI](./openapi.yaml)

补拉和 Webhook 同时复核关系两端的项目授权、工作项流程和关系状态。 [项目端点授权](../internal/data/openplatform/access.go)

事件发生时，安装须具备 `events:read` 和两端项目授权。出队、补拉、发送前核验及重投均检查两端授权代次、关系状态、工作项可见性与实际采用的流程。以成员身份直接补拉还要求该成员本身属于两端项目。任一端项目权限移除后，重新授予会产生新代次，之前的事件继续不可见。新增权限不会扩大历史事件的受众。用关联事件回查工作项时，应用还须具备相应的 `work_items:read` 权限。已发送的副本由接收端处理。[OpenAPI](./openapi.yaml)

写入时，工作项类型须对项目全员可见且没有读取组限制。记录属性命中任何受限受众规则时，事件仅供内部使用。补拉、Webhook 入队、领取、发送前核验、重投和自动化均按当前范围和记录权限再次筛选。记录被清除或受众收紧会阻止投递。权限放宽只能恢复快照中已有的内容。

`work_item.created` 的 `ownerId` 仅在所引用的工作项可公开读取时提供。移动产生的创建信号省略 `origin`。`fieldIds` 只保留写入和读取时均允许公开的字段，顺序与事件一致。仅修改受限字段的更新会被跳过。类型变更时，原类型须仍对全员可见且没有受众规则，才提供原类型、流程、状态和仍可公开的 `droppedFieldIds`。

评审事件要求来源工作项和关联工作项均可公开读取，写入时校验绑定和来源节点在原始及当前流程修订中的可见性。读取时按来源工作项的当前类型复核绑定、绑定原始配置修订和当前固定流程中的节点。任一修订缺少该节点或节点受限时，跳过整个事件。`work_item.review_element_added` 和 `work_item.review_element_trimmed` 提供 `workflowId`、`nodeId` 和 `deliverableId`，裁剪事件允许交付物处于回收站。`work_item.review_issue_raised` 提供 `workflowId`、`nodeId` 和 `issueRecordId`。

`work_item.import_completed` 的摘要来自导入事务提交的终态计数。补拉和投递复核导入类型的当前公开权限。清理导入会话后，摘要仍可在事件回放期内补拉，也可在投递重放期内重投。游标之后若有仍可见但已超过七天的摘要，即使后面有新事件，补拉也会返回 `410 event_cursor_expired`。

`work_item.roles_changed` 的订阅数据包含变更的 `roleIds`，可据此按当前授权重新读取工作项。角色指派仍按工作项可见权限投影。

`work_item.deleted` 与 `work_item.recovered` 的资源类型均为 `work_item`。公开数据分别包含 `deletedAt` 和 `previousDeletedAt`，均为必填的日期时间。信封提供原工作项 ID 和事件 ID。标题、字段值和操作者留在内部记录。客户补拉和 Webhook 只投递已在提交时生成公开快照且仍满足当前项目授权与工作项可见条件的事件。

被删除的工作项仍可发出对应的删除信号。若工作项恢复后保持可见，同一订阅可按提交顺序补拉删除和恢复。工作项再次处于删除状态时，补拉和投递会跳过此前的恢复信号。收到恢复信号后，按当前权限重新读取工作项。原本已归档的工作项恢复后仍处于归档状态。

附件暂存仅建立项目内的上传记录。附件字段的绑定、解除或顺序变化随工作项提交，沿用工作项事件和字段投影。订阅方可根据工作项 ID 重新读取工作项，再按当前权限下载其中引用的文件。公开事件载荷只提供相应的工作项变更元数据。[OpenAPI](./openapi.yaml)

工作项类型的操作权限随项目定义发布生效。工作项命令通过当前操作权限检查后，业务记录、审计和事件一起提交。

补拉的 `hasMore` 只表示同一快照内还有可见事件。续页从显式检查点、订阅起点或最后一个已交付事件之后开始。空页保留原有续页位置。消费者处理完成后保存返回的 `nextCursor`。排在现有续页位置之后的事件可在权限变化后进入后续结果。补拉与检查点游标长度固定，经过认证和加密，绑定订阅、授权代次及调用者身份。应用更换访问令牌可以继续使用同一安装的游标。订阅起点可交给该订阅的授权读取者。无效游标返回 `400 invalid_cursor`。

游标失效时，先获取新的订阅检查点，再通过 `GET /open/v1/projects/{projectId}/records` 分页读取应用可见的活动工作项并核对本地记录。完成对账后从保存的检查点继续补拉，按事件 ID 去重，并为后续工作项变更重新读取当前已授权状态。

恢复后，若该游标最后实际交付的事件已不存在或其位置被另一事件占用，补拉返回 `410 event_cursor_history_changed`。通过新检查点重新对账后继续消费。检查点和订阅起点存储提交序号，清理隐藏事件不会改变起点。常规补拉只推进到该读者最后实际收到的事件。消费者可以在运维宣布恢复后主动获取新检查点并对账。清理历史应保留仍用于验证已交付事件的位置及事件 ID。

## Webhook 投递与去重

入队时必须仍有可投递内容。投递行保存事件发生时封存的完整公开快照。首次发送、自动重试和手动重投都按该次尝试的权限裁剪，发送前再次核验。例如，同时修改标题和字段，若入队前该字段已受限且发送时仍受限，接收方只能看到标题变更信号。若重试时字段恢复公开，该次请求可以再次包含快照中的字段 ID。不同尝试的正文可能不同。

同一事件可以投递给多个订阅。正文中的 `event_id` 标识事件，请求头 `webhook-id` 标识该订阅的一次投递，对应 [OpenAPI](./openapi.yaml) 的 `WebhookDelivery.id`。自动重试和手动重投沿用该投递 ID。每次请求都重新计算 `webhook-timestamp` 和签名，时间戳、签名和尝试次数都不能用作去重键。

接收端可能已经提交业务变更，但成功响应在途中丢失，发送端随后再次投递。**接收端必须按投递 ID 持久去重**，并能处理并发到达的重复请求。

1. 对每次请求先验证 `webhook-signature`。HMAC-SHA256 的签名输入为 `webhook-id.webhook-timestamp.原始请求体`，正文须使用收到的原始字节。类型为 `subscription.verification` 的验证消息在验签后回显 `{"challenge":"收到的值"}`。[Standard Webhooks 签名规范](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md)
2. 处理业务事件时，用 `webhook-id` 建立唯一约束，在同一事务中写入去重记录和业务变更。若需异步执行，可在该事务中持久化待办，并将投递 ID 传给下游用于幂等处理。
3. 仅在提交成功后返回 HTTP `2xx`。已提交的重复投递直接返回 `2xx`，不重复执行业务动作。首次处理回滚时应允许重试，不能留下已成功的去重记录。

投递 ID 由租户、订阅和事件确定。若备份保留了 outbox 和对应的日志位置，但未保留投递行，恢复后重新入队仍会生成相同的 ID。恢复对外投递前需恢复原签名主密钥并核对备份之后发生的撤权。

## 空间配置事件

`space.settings_updated` 记录空间资料或节点延期设置的有效变更。资源类型为 `space_settings`，资源 ID 为所属空间 ID。数据含独立的设置 `revision` 与按固定顺序排列的 `changedFields`，字段名沿用 OpenAPI 命名。数据值可用空间成员身份读取，变更前后快照保存在空间审计。设置、审计和内部 outbox 同事务提交。相同内容且修订匹配时沿用当前修订。项目订阅的事件目录维持项目作用域。

`space.user_group_created` 与 `space.user_group_updated` 记录空间自定义用户组的创建、修改、停用及个人名单或部门绑定变动。资源类型为 `space_user_group`，数据含 `groupId` 和 `revision`。名单和部门绑定快照保存于空间审计。成员移出空间引发的个人组撤权逐组写入同一事务，部门继承同时受当前空间准入限制。

`space.system_department_grants_updated` 记录空间成员和管理员两个系统组的部门绑定变更。内部审计保留前后绑定与修订。有效角色随组织目录实时计算，目录更改在租户审计记录。空间系统组事件沿用内部空间 outbox。

`space.membership_updated` 记录空间系统组关联的成员变动。资源类型为 `space_member`，数据含 `memberId` 和 `action`，其中 `action` 为 `added`、`role_changed` 或 `removed`。新增和角色变更还包含当前 `role`。上述事件保存在内部空间 outbox。

每个空间的访问策略从修订 1 开始，空审批名单表示不接受申请。`space.access_policy_updated` 记录审批名单的有效变更，资源为 `space_access_policy`，资源 ID 为当前空间 ID。内部事件数据包含设置修订，空间审计详情保留审批名单前后值。

`space.access_request_submitted`、`space.access_request_superseded` 和 `space.access_request_decided` 记录申请状态变化。资源为 `space_access_request` 及其申请 ID，事件数据包含 `status`。重提时，旧申请失效与新申请入队同事务提交。批准时，新授予的空间成员权限另记 `space.membership_updated`，与审批决定一同提交。幂等重试沿用原申请和已提交事件。受控申请记录保存理由和通知接收范围，事件走内部空间 outbox。 [空间访问申请与审批](../internal/data/definition/space_access_requests.go)

申请提交和决定的事务同时写入站内通知。待审批通知按提交时的接收人生成，决定通知只发给申请人。成员使用个人收件箱读取当前可见的通知和已读状态。通知包含事件关联的申请标识和当前状态，仍从审批接口查询理由。 [成员站内通知](../internal/data/notification/space_access_writer.go)

共享全景视图新增、修改、移入回收站和恢复时，在所属空间写入内部 `space.panorama_view_created`、`space.panorama_view_updated`、`space.panorama_view_deleted` 和 `space.panorama_view_restored`。访问策略、固定清单和排期导航变更使用 `space.panorama_view_updated`。事件资源包含类型 `panorama_view` 和视图 ID，数据仅包含 `viewId`。空间审计和 outbox 使用同一个事件 ID，与视图变更在同一事务提交。调用方通过相应的授权接口获取当前配置及修订。客户订阅继续使用公开项目事件目录。

共享全景图表新增、修改、移入回收站和恢复时写入内部 `space.metric_chart_created`、`space.metric_chart_updated`、`space.metric_chart_deleted` 和 `space.metric_chart_restored`。资源类型为 `metric_chart`，数据包含 `chartId`、`ownerKind`、`ownerId` 和本次变更后的图表 `revision`。当前图表的 `ownerKind` 为 `panorama_view`。图表变更与审计及 outbox 同事务提交。图表的查询配置、显示配置和结果通过各自的授权接口读取。

共享项目视图图表的相同操作写入内部 `project.metric_chart_created`、`project.metric_chart_updated`、`project.metric_chart_deleted` 和 `project.metric_chart_restored`。事件的项目范围与图表归属项目相同，`ownerKind` 为 `project_view`。个人视图的图表变更不会进入共享项目审计和 outbox。

度量看板按其归属空间或项目写入内部审计。`space.metric_board_*` 和 `project.metric_board_*` 记录创建、更新、调整访问范围、移入回收站和恢复，资源类型为 `metric_board`，数据仅包含 `boardId` 和 `revision`。看板图表沿用归属范围的 `metric_chart_*` 事件，`ownerKind` 为 `metric_board`。客户事件订阅只使用公开目录中的事件类型。

`space.project_template_published` 记录模板所属空间发布的不可变版本。资源为 `project_template`，数据包含 `templateId`、`spaceId`、`templateRevision` 和 `draftRevision`。空间管理员凭模板所属空间的权限发布。采集来源由模板版本记录，来源元数据受项目权限保护。模板版本、空间审计和 outbox 同事务提交。

`space.project_template_deleted` 和 `space.project_template_restored` 记录空间范围内的项目模板删除与恢复。资源为 `project_template_lifecycle`，数据包含 `templateId` 和 `lifecycleRevision`。生命周期修订独立于草稿和发布修订。空间审计和内部 outbox 随模板状态同事务写入，管理员可在空间配置审计中按事件类型和资源查询。客户项目订阅仍使用公开项目事件目录。

`project.deleted`、`project.restored` 以及对应的 `space.project_deleted`、`space.project_restored` 是项目回收和恢复的内部事件。资源为 `project_lifecycle`，数据是 `projectId` 和 `lifecycleRevision`。项目与所属空间的审计、outbox 和状态同事务提交。回收期间，空间管理员可从空间配置审计查看操作。项目恢复后，项目管理员可从项目配置审计查看历史。生命周期事件在内部事件流重放，客户订阅沿用原有事件目录。

`space.deleted` 和 `space.restored` 是空间回收和恢复的内部事件。资源为 `space_lifecycle`，数据包含 `spaceId` 和 `lifecycleRevision`。空间状态、操作人和时间的审计及空间 outbox 同事务写入。空间恢复后，有配置审计权限的人员可查这些事件。客户订阅继续使用公开项目事件目录。

`space.project_template_draft_derived` 记录空间管理员从确切发布版本创建独立模板草稿。资源为新建的 `project_template`，数据记录新模板、空间、草稿修订以及 `sourceTemplateId` 和 `sourceTemplateRevision`。模板草稿、空间审计和内部 outbox 同事务提交。客户项目订阅使用公开项目事件目录。

`space.project_template_components_imported` 记录模板草稿导入组件。资源为 `project_template_draft`。数据包含目标 `templateId`、`draftRevision`、来源 `sourceSpaceId`、`sourceTemplateId`、`sourceTemplateRevision`，以及 `added` 组件的 `kind`、`sourceId` 和 `targetId`。草稿、审计和 outbox 同事务提交。

`work_item.workflow_migrated` 每条实际迁移的工作项写入一条。内部审计记录批次、迁移凭证、来源和目标版本、节点与角色对应关系。客户订阅按当前工作项权限投影，包含当前流程和前后状态。标记新增节点完成或沿用历史完成记录归入迁移事件，成员审批事件由日常节点操作产生。

## 租户权限组审计

`tenant.permission_group_created` 和 `tenant.permission_group_updated` 是租户范围内的审计事件，以组 ID 和组修订定位变更。组信息、个人名单、部门绑定和审计在同一事务提交。项目权限计算读取当前有效组成员。组织目录的真实变更按租户、操作人和目录修订写入 `tenant_organization_directory_events`。部门层级和个人名单的快照留在租户审计中，项目客户订阅沿用公开事件目录。

受权限组限制的工作项、关联端点或字段按客户应用身份投影。公开订阅不会取得成员组授权。只改动受限字段的更新保留内部审计。已入队事件在补拉和实际发送前重新检查当前发布配置。

工作项命中条件可见规则时，客户应用按当前字段值和发布规则重新判定访问。创建事件中的归属引用需对应用可见，关联事件需两端均可见。事件写入时生成公开快照，补拉、Webhook 发送及重投继续检查当前字段值和规则。客户可沿用工作项列表对账，更新本地可访问记录集合。

要求关联项参与资格或角色的规则沿用相同客户事件投影，应用安装没有成员参与资格。创建工作项时提交 `initialLinks`，工作项的创建事件和各关联建立事件在同一事务写入。创建事件排在本次新建关联的建立事件之前。事件投影使用本次事务内写入的关联及工作项授权。

## 内部 Kafka 传输

内部消息采用 CloudEvents 1.0 的 Kafka 二进制形式，消息头存放属性，消息体是 Protobuf 字节。领域主题 `aster.<domain>.v1` 的分区键是 `租户/聚合类型/聚合ID`，`ce_sequence` 在每个聚合内从一连续递增。共享的 `aster.project-stream.v1` 以 `租户/项目ID` 为键，承载领域消息的副本和生效标记。副本用 `ce_originid` 指回原消息并沿用其序号，标记的序号是自身代次。键、消息头和消息体合计不超过 256 KiB。 [消息格式](../internal/biz/eventbus/message.go)

[`AppendMessageTx`](../internal/data/outbox/message.go) 在业务事务内暂存消息。提交前按租户、来源、目的地和分区键划分消息流，在 `message_relay_streams` 分配流内序号，编码后同时写入 `message_outbox` 和 `message_relay_queue`。回滚到保存点会丢弃此后暂存的消息。

[`ones relay-messages`](../internal/data/eventbus/message_relay.go) 每次只领取流中最早未发布的消息，根据目的地选择主题。同一事件在不同目的地独立确认。发送前校验消息及摘要，校验失败只阻塞该流。追踪头在发送时加入，计入大小，不计入摘要。发送结果不确定时中继可能重发。

[`MessageInbox`](../internal/data/outbox/message_inbox.go) 按消费者、租户、来源和事件 ID 去重。领域流核对聚合序号，项目流为各来源统一分配项目序号。`message_inbox_streams` 的流进度、业务处理结果、`message_inbox` 收件记录和 `message_offsets` 的分区下一位移同事务提交，随后才向 Kafka 确认。清理收件记录时保留流进度。

消息损坏或同一位置处理失败五次时，`message_quarantine` 记录暂停状态，只暂停该分区。数据库和消息代理中断不计入失败次数。[`MessageConsumer`](../internal/data/kafkaevents/message_consumer.go) 重新分配分区时从库内位移恢复，保留暂停状态。修复后核对原键、有序消息头和消息体的摘要，原位处理成功后解除暂停。

当前业务命令未调用 `AppendMessageTx`，也没有注册业务消息消费者。客户通过订阅目录、签名回调和补拉 API 获取授权范围内的业务事件。跨项目依赖和跨空间联动派生的系统流转按正常业务事件记录。用于阻止自动化规则循环触发的原始运行引用只存内部审计。
