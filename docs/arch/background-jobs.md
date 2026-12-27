# 后台任务运行契约

`run-workflow-jobs` 运行节点意图、跨项目节点启动、流程升级、类型复用、邀请角色授予、跨空间同步、分批导入、后台导出、后台批量修改、工作项状态时段计算、到期提醒和定期维护。设为 inline 的 `serve` 和独立进程使用相同的[工作流构造函数](../../internal/server/worker/workflow.go)。[队列运行器](../../pkg/jobrunner/runner.go)负责轮询、退避和退出时等待在途任务完成。`run-automation` 为六个调度队列各开一个循环。

`deliver-events` 独立运行 [Webhook、通知渠道和两条邮件队列](../../cmd/internal/cli/delivery.go)，每条启用的队列各有四个并发循环。未配置 SMTP 时，`identity_mail` 保持空闲，`notification_mail` 不启动。配置了 `ONES_SMTP_ADDR` 却缺少 `ONES_IDENTITY_KEY` 时，整个进程无法通过[配置校验](../services.md#邮件)。

- [身份邮件](../../internal/data/identity/verification_codes.go)（`identity_mail`）用身份密钥解密验证码、组织邀请和应急登录通知。发送成功后删除待发内容，过期邮件由队列清理。
- [成员通知邮件](../../internal/data/notification/mail.go)（`notification_mail`）按成员偏好即时投递或每日汇总。发送前复核成员状态、已验证邮箱、通知偏好和来源可见性。

两条邮件队列在事务外发送邮件。结算成功、失败和重试时，租约令牌必须匹配，且按数据库时间仍未过期。每日汇总在锁定成员偏好时也检查租约。

`record_batch` 以创建者当前的权限，对创建时固定的最多 5000 条工作项逐组执行修改、流转、归档或删除。每组最多 50 条，与进度在同一个事务内提交，因此不会重复或遗漏；被拒的工作项单独记下原因，不影响其他工作项。修订号已变化的工作项会被拒绝。一次最多运行约 30 秒，然后让出给下一个任务；取消时，正在修改的一组会回滚。记录在 24 小时后删除。成员工作交接（`POST /open/v1/projects/{projectId}/member-handovers`）复用同一队列（`action = 'update'`，`handover = true`），每组在组织目录、双方成员与账号及项目写锁内复核项目管理员身份、参与成员状态和预览令牌，并通过现有工作项与节点命令提交变更；读取交接拒绝明细时再次核对项目管理员权限和当前行可见性。

`record_export` 以创建者当前的权限，在同一个只读快照内生成最多 5 万行、50 MiB 的文件，再写入私有对象存储。运行它的进程须有与 `serve` 相同的 [S3 配置](../attachment-storage.md)，未配置时该队列保持空闲，导出一直排队到 24 小时后过期。单次尝试上限 10 分钟，最多三次，每租户同时运行两个。停机时立即放弃当前尝试并归还任务，不计入失败次数。每次尝试使用独立的对象键，迟到的写入不会覆盖后来的文件。`record_export_expiry` 每分钟清理已取消和到期导出的文件，再删除到期记录。

`run-file-jobs` 独立运行 `file_open`、`file_seal`、`file_verify`、`file_expire`、`file_gc` 五个队列。存储操作在数据库事务外执行，结算同时检查会话修订和有效租约。整件校验按字节数除以 `ONES_FILES_VERIFY_MIN_BYTES_PER_SECOND`（默认 10 MiB/s）向上取整到秒，再加 30 秒。认领时确定截止时间，以会话到期为上限。续租始终传入同一截止时间，回读提前结束以保留结算时间。其余队列继续使用进程预算。`file_reconcile` 在启动时及其后每 24 小时核对账目和存储清单。技术失败上限四次，清理死信保留用量。详见[附件部署和对账](../attachment-storage.md)。

`run-media-jobs` 独立运行 `media_process` 和 `media_cleanup`。每次尝试通过双向 TLS 访问独立的 gVisor 启动器。提交派生物清单和用量后，在同一事务的最后用 `Complete` 复核令牌。撤销、超时或失租的产物不对外可见。详见[媒体处理与验收](../media-processing.md)。

工作流任务 `comment_file_cleanup` 每分钟回收最多 100 个因工作项被物理删除或旧版本删除评论而失去归属的附件。它在同一事务内解除绑定并交给 `file_gc`，保留已签发链接的宽限期。普通软删除工作项仍保留附件。

## 租约和失败

业务表保存任务内容与终态。`background_job_leases` 按队列、租户、作用域和任务代次登记当前认领令牌、过期时间、重试次数和死信状态。默认租约 45 秒，每 15 秒续期。超时后新 Worker 可认领，原 Worker 的旧令牌无法提交业务结果。

### 事务内认领和结算

先锁业务行并复核当前代次，再调用 [jobs 事务接口](../../internal/data/jobs/store.go)。调用方负责提交或回滚，禁止拿租约锁反向获取业务锁。

| 调用 | 使用条件和结果 |
|---|---|
| `store.ClaimTx(ctx, tx, key, deadline)` | 与 `Claim` 共用认领条件。忙碌、退避、死信或截止时间已过时返回空租约。成功时把令牌与业务代次同事务保存，`LeasedUntil` 是认领时数据库给出的到期时间。 |
| `store.RenewTx(ctx, tx, lease, deadline)` | 精确匹配仍有效的令牌，返回新的数据库到期时间。认领和每次续租均传入当时有效的业务截止时间，零值表示仅受租期限制。外部运行时只在收到合法心跳后续租，不启动服务端 `KeepAlive`。 |
| `store.Fence` / `store.Complete` | 工作者提交业务结果前最后核对有效令牌。保留租约用前者，完成并删除租约用后者。收到 `ErrLeaseLost` 就回滚该次写入。 |
| `store.RetireTx(ctx, tx, lease)` | 管理侧撤销已核准的单次执行，必须传精确令牌，可以退役已过期的原持有者。令牌缺失或被替换时返回 `ErrLeaseLost`。同一 Run 下多次执行只退役指定代次。 |
| `jobs.SettleTx(ctx, tx, key)` | 仅用于锁内确认整个不可复用的业务代次已终结。清除该完整键下的活租约或无令牌重试，已清理时可重复调用，保留死信诊断。不可代替工作者的 `Complete` 或用来取消可复用键下的某次执行。 |

导入会话 UUID 唯一标识一次导入。发现候选后，在短事务中用 `FOR UPDATE SKIP LOCKED` 重新检查会话状态、到期时间和项目范围，再认领。取消、失效及过期删除也先锁同一会话再结算。取消重放不重复发出完成事件。回退任一事务时，业务和租约一起回退。

智能体以 `agent_run`、组织、项目、Run ID 组成租约键。首次领取固定执行截止时间，重领沿用原时限。领取返回空租约时，领域层用数据库时间区分已超时和暂时占用。机器心跳只报告在线状态和需要停止的代次，只有当前代次的新心跳序号能续租。准备期最长 90 秒。

[运行时策略](../../internal/data/agent/service.go) 默认在机器 45 秒未上报时停止派发新任务，空轮询返回 `Retry-After: 5`。通过 `WithRuntimePolicy` 可设置离线阈值和重试秒数。登记返回的机器心跳周期最多 15 秒，并按离线阈值的三分之一向下取整。低于 3 秒的离线阈值和非正重试秒数沿用原策略。

提问成功即收回本代凭据和租约。触发人可先回复，运行时回报 `stopped` 或项目管理员确认停止后才能领取下一代。挂起后恢复会保留未答的问题，等待和挂起期间仍计入原执行时限。机器上报同一次执行的用量时按采样序号记录累计值，重传同一采样不会重复计数。

工作流任务组每 5 秒运行一次 [智能体清理](../../internal/data/agent/recovery.go)，每批最多 32 条。未启动失约按 `jobs.RetryDelay` 退避，第三次失约结束为失败。启动后失联则挂起，禁止自动重跑。清理器锁定 Run 后复核实际租期，释放代次时清空 R 摘要并使用精确令牌调用 `RetireTx`。清理延迟不会延长旧令牌的权限。

文件任务先锁 `file_uploads` 当前行，按项目、上传 UUID 和阶段调用 `ClaimTx`。开启、封存及整件校验的认领和 `RenewTx` 都受会话绝对截止时间限制。`job_ready_at` 记录任务框架返回的下一次可轮询时间，认领与结算仍以任务框架为准。回收不受上传截止时间限制，重试耗尽时此列留空，保留清理责任和用量。

每个上传 UUID 只经历一次开启、封存和校验。取消或到期会在会话事务内用 `SettleTx` 结清失效阶段，保留死信和独立的回收任务。工作者自己的结果仍由 `Complete` 或 `FailTx` 校验令牌。已发出的创建和合并请求预留两分钟清理宽限。周期对账只对复核过的残留对象或单次 MPU 认领短任务，按执行令牌结算，不参与退费。

### 重试与死信

认领短事务结束后才进入领域事务。领域事务按既有项目、空间和工作项顺序加锁，提交前核验租约。正常等待可释放租约，技术失败在独立事务记账。需要同时写业务终态的失败，先按领域锁序取锁，再校验令牌并原子写入死信。导入耗尽重试次数时，结算事务最多等待项目锁 2 秒。到达上限后项目锁仍繁忙，才先登记死信并释放名额，由维护任务在项目锁可用后补记终态与完成事件。自动化在项目锁繁忙时独立记录已耗尽的尝试次数。后续轮询只收尾，并在一次事务内完成死信登记和对应的游标或收据更新。

节点会签达到技术重试上限后，该次后台执行停止自动重试。当前轮次内的有效会签意见仍可参与会签。成员可用新的幂等键提交意见，生成新的任务并取代本人原意见。同一幂等键只返回原受理回执，后台执行诊断留在运维记录中。

Webhook 和通知渠道以持久化的上次认领时间轮转租户及端点。单租户按队列最多两个在途，单端点一个。端点连续三次传输超时后暂停一分钟，之后允许一个探测。重放可能重复投递，接收侧以投递标识去重。有效 Webhook 订阅上限为每个安装 32 个、每个项目 64 个。未完成导入上限为每个安装 40 个、每个项目 20 个。

## 停机和监控

收到 SIGTERM 后停止新认领。在途任务继续执行至停机期限，进程保留短时结算窗口记录失败和退避。强制取消后，超出总停机预算的尝试由租约过期机制接管。可通过 `ONES_WORKER_ATTEMPT_TIMEOUT`、`ONES_WORKER_POLL_INTERVAL` 和 `ONES_WORKER_SHUTDOWN_TIMEOUT` 配置，值使用 Go duration 格式。停机预算默认是单次执行期限加 4 秒，部署终止期限应覆盖这段时间以及 HTTP 排空时间。

`ones.worker.execution.duration`、`ones.worker.runs` 和 `ones.worker.retries` 记录执行和重试。`ones.worker.runnable_observed` 以 0 或 1 表示各自动化队列最近一次成功轮询是否找到可运行任务。

部署前执行 `migrate`，再以迁移角色执行 [运行时授权脚本](../../deploy/postgres/provision-runtime.sql)。架构门禁登记租约表和轮转表的写归属，锁位点收录于 [SQL 显式锁位点索引](lock-and-cursor-inventory.md)。

### 积压采集与告警

共享库的每条可观测队列只由运行它的进程采集。流程队列由 `run-workflow-jobs` 采集，内联部署改由 `serve` 采集，两者只启一个。工作项状态时段（`work_item_status_spans`）仍需读取项目表，由[共享库采集器](../../internal/data/query/backlog/worker.go)查询。文件、自动化和 Webhook 与通知渠道投递分别由 `run-file-jobs`、`run-automation` 和 `deliver-events` 采集。独立 Worker 只采集[本服务](service-boundaries.yaml)已接管且本次选中的可观测队列。周期清理、到期提醒、`agent_run`、两条邮件队列和两个媒体任务不报积压。交接时[先禁旧再启新](../services.md#队列交接)。

每次任务采集共用一个只读可重复读事务和首次查询的 `statement_timestamp()`。事件采集只执行一条只读语句。两者均不认领任务，空队列报零，查询失败或超过两秒跳过该次采集。看板应区分零值和缺失样本。

共享库仅 `ones relay-events` 上报 `ones.event.backlog.count` 和 `ones.event.backlog.oldest_age_seconds`，维度为 `backlog_database` 和 `queue`。

| 队列 | 计数和年龄 | 处置 |
|---|---|---|
| `relay` | v1 和 v2 两条队列中所有 `published_at IS NULL` 的行，包括阻塞、退避和持有租约的条目。年龄从 v1 的 `occurred_at` 和 v2 的 `created_at` 中最早的一条算起。 | 用 `ones inspect-event-pipeline` 核对事件总数和阻塞队头。两条队列都由 `ones relay-events` 采集，`ones relay-messages` 不另报。 |
| `inbox_quarantine` | 只计 `event_projection_quarantine_v2` 中 `paused=true` 的记录，年龄从最早的 `failed_at` 算起。尚无版本二消费者时为零。 | 数量大于零即告警。v1 隔离后仍推进位移，历史记录只供巡检。 |

### 自动化告警切换

1. 保留旧版 `ones relay-events` 的 `queue="outbox"` 观测源、看板和告警。它统计每条规则匹配的全部未处理事件。发件归档与中继入队同事务，没有第三条待发队列。
2. 原位升级唯一的自动化 Worker。先让旧版 `ones run-automation` 停止认领并排空任务，再启动新版。保持 `automation_event` 启用，由新版 Worker 执行并采集。此时仍运行旧版中继。
3. 观察 `ones.worker.backlog.count{queue="automation_event",outcome="queued"}` 和 `ones.worker.backlog.oldest_due_age_seconds{queue="automation_event"}`。一条启用规则积压十个事件只计一个队头。分别核对退避、阻塞时游标未推进，年龄仍从队头的 `occurred_at` 持续增长，再按队头数和最老年龄校准阈值。
4. 确认新样本及[缺样告警](#缺样告警与无标签回退)生效后，切换看板和告警，记录切换时间。撤下旧告警后才能升级 `relay-events`，新版中继不再发送 `outbox`。

回退时按相反顺序操作。若中继已升级，先按下文切回兼容规则，再停新中继并恢复旧版。确认 `outbox` 有新样本，恢复旧阈值、看板和告警后再撤下队头告警。最后排空并回退唯一的自动化 Worker。旧版在退避时推迟计龄、阻塞时不计龄，不能沿用新版阈值。

升级后，如需巡检旧口径总量，可在共享库按需执行以下只读 SQL。它沿用旧版的规则版本、事件来源及导入过滤条件，同一事件匹配多条规则时分别计数。`inspect-event-pipeline` 只核对中继积压。

```sql
SELECT count(*) AS pending_automation_events
FROM automation_rules h
JOIN automation_rule_revisions r
  ON (r.tenant_id, r.project_id, r.rule_id, r.revision) =
     (h.tenant_id, h.project_id, h.id, h.current_revision)
JOIN automation_rule_progress p
  ON (p.tenant_id, p.project_id, p.rule_id, p.rule_revision) =
     (r.tenant_id, r.project_id, r.rule_id, r.revision)
JOIN event_outbox e
  ON (e.tenant_id, e.project_id, e.event_type) = (r.tenant_id, r.project_id, r.trigger_event_type)
JOIN event_relay_queue q
  ON (q.tenant_id, q.scope_kind, q.scope_id, q.event_id) = (e.tenant_id, 'project', e.project_id, e.event_id)
JOIN audit_events a ON a.id = e.event_id
WHERE h.deleted_at IS NULL AND e.customer_visible AND q.stream_sequence > p.last_position
  AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed',
                                   'automation.collection_scheduled', 'automation.recurring_scheduled')
  AND a.actor_automation_run_id IS NULL AND a.caused_by_automation_run_id IS NULL
  AND a.actor_cross_space_sync_job_id IS NULL
  AND (r.trigger_event_type <> 'work_item.created'
       OR coalesce((r.trigger->>'includeImported')::boolean, false)
       OR coalesce(a.details->>'origin', '') <> 'import');
```

### 同库去重与跨库汇总

旧 `ones` 的各命令默认使用 [OTel 服务名](https://opentelemetry.io/docs/specs/semconv/resource/service/) `ones`，其他角色默认使用 `ones-<role>`，如 `ones-project` 和 `ones-sample`。项目服务的 API 和 Worker 共用服务名，资源属性 `ones.role` 分别为 `project` 和 `project.worker`。每次启动生成独立的 `service.instance.id`。按 [Prometheus OTLP 映射](https://prometheus.io/docs/guides/opentelemetry/)，服务名和实例 ID 对应 `job` 和 `instance`。

采集端补齐 `env`。所有积压指标都带 `backlog_database`，每个环境中每个逻辑库只用一个固定别名。旧 `ones` 与五个共享库服务默认用 `shared`，独立库服务默认用角色名。按需设置 `ONES_OTEL_BACKLOG_DATABASE`（格式 `^[a-z][a-z0-9_-]{0,31}$`），同库所有进程和副本保持一致，异库必须区分。不要填连接串、租户或实例标识。覆盖 `ONES_OTEL_SERVICE_NAME` 不影响去重。

交接前先确认所有采集端已带库标签。以下 PromQL 排除无标签的旧样本，避免升级期间把它们当作另一个库。内层在同一环境、同一库内取最大值，保留队列、计数状态和租户槽位。单库告警和 KEDA 使用内层并限定目标环境和库。跨库合计数量，年龄取最大值。汇总租户指标前须统一槽位映射。由 Worker 采集时至少保留一个副本，缩零前先把采集移交常驻进程。

```promql
sum by (env, queue) (max by (env, backlog_database, queue) (ones_event_backlog_count{backlog_database!=""}))
max by (env, queue) (max by (env, backlog_database, queue) (ones_event_backlog_oldest_age_seconds{backlog_database!=""}))
sum by (env, queue, outcome) (max by (env, backlog_database, queue, outcome) (ones_worker_backlog_count{backlog_database!=""}))
max by (env, queue) (max by (env, backlog_database, queue) (ones_worker_backlog_oldest_due_age_seconds{backlog_database!=""}))
sum by (env, queue, outcome, tenant_slot) (max by (env, backlog_database, queue, outcome, tenant_slot) (ones_worker_tenant_backlog_count{backlog_database!=""}))
max by (env, queue, tenant_slot) (max by (env, backlog_database, queue, tenant_slot) (ones_worker_tenant_backlog_oldest_due_age_seconds{backlog_database!=""}))
max by (env, backlog_database, queue) (ones_event_backlog_count{queue="inbox_quarantine",backlog_database!=""}) > 0
```

例如交接 `workflow_upgrade` 时，回看窗口里同库的 `ones` 留有 5 条、80 秒，`ones-project` 新报 4 条、90 秒。去重后为 5 条、90 秒，旧样本退出窗口后只剩新值。若另一库报 2 条、55 秒，重叠期全局为 7 条、90 秒。回退到带标签的版本时沿用同一库名。

### 缺样告警与无标签回退

从部署清单列出每个环境的预期库和启用队列，为每个组合生成一条规则。不要从当前样本反推清单，否则整库消失时也会丢掉检查项。下例用 [`absent_over_time`](https://prometheus.io/docs/prometheus/latest/querying/functions/#absent_over_time) 检查生产共享库的流程升级队列。窗口应覆盖多个采集周期。事件队列换用 `ones_event_backlog_count` 并去掉 `outcome`。

```yaml
groups:
  - name: backlog
    rules:
      - alert: BacklogSampleMissing
        expr: absent_over_time(ones_worker_backlog_count{env="prod",backlog_database="shared",queue="workflow_upgrade",outcome="queued"}[5m])
```

交接空窗超过窗口即告警，即使其他库仍有样本。缺样期间将跨库总量标记为不完整，暂停据此解除积压告警或缩容，不能补零。

回退到无库标签的旧镜像时，**先切规则，再回退镜像**。

1. 为目标库恢复单库告警、缺样检查与扩缩容规则。过渡期同时接受该库的带标签样本和指定来源的无标签样本，按队列取最大值，保留原有的 `outcome` 和 `tenant_slot` 维度。仅当来源唯一对应此库时才可用 `job` 区分，否则先在采集端补固定库标签。其他库保持原规则。
2. 确认兼容规则收到当前样本后，停用该组合的纯库标签规则，暂停依赖它的跨库汇总告警，再按[队列交接](../services.md#队列交接)回退镜像。核对旧端新样本的时间戳和队列名，自动化按[告警切换](#自动化告警切换)恢复 `outbox`。
3. 重新升级时先确认每个预期组合都有带库标签的新样本，再恢复按库缺样检查及跨库规则，最后撤下兼容规则。

例如，生产环境的旧 `job="ones"` 只连接共享库时，过渡期仅在新旧两端都缺样时告警。

```promql
absent_over_time(ones_worker_backlog_count{env="prod",backlog_database="shared",queue="workflow_upgrade",outcome="queued"}[5m])
and on (env, queue, outcome)
absent_over_time(ones_worker_backlog_count{env="prod",job="ones",backlog_database="",queue="workflow_upgrade",outcome="queued"}[5m])
```

### 按租户观察队列

| 全库指标 | 按租户槽位的指标 | 含义 |
|---|---|---|
| `ones.worker.backlog.count` | `ones.worker.tenant.backlog.count` | 按 `queue` 和 `outcome` 统计数量。积压 `queued` 包括未来任务和运行中的任务，可能与 `running`、`retry_pending`、`dead_letter` 重叠。`circuit_open` 统计熔断中的投递目标。 |
| `ones.worker.backlog.oldest_due_age_seconds` | `ones.worker.tenant.backlog.oldest_due_age_seconds` | 按 `queue` 取当前时间距最早到期且尚未完成任务的秒数。到期后仍在运行的任务继续计时。未来到期、已终结、过期导入及待审批的类型复用不计。除自动化事件队头外，死信不计。 |

等待时间从当前轮次的计划执行时间算起。流程升级和导入使用 `available_at`，导入最早从入队时算起。跨项目启动使用 `ready_at`，节点意图、跨空间同步、类型复用和投递使用 `next_attempt_at`。Webhook 和通知渠道投递在认领时将本轮到期时间保存在 `last_due_at`，等待时间延续到投递完成或重新排期。同代任务失败退避后取业务时间与租约重试时间的较晚者，`automation_event` 在退避或阻塞期间仍按队头发生时间计龄。到期任务可能还需等待锁、配额或熔断恢复。

文件任务按租户、项目、上传 ID 和阶段关联租约。`file_open`、`file_seal`、`file_verify` 从 `stage_due_at` 计时，认领和续租更新的 `job_ready_at` 只用于轮询。会话过期后仅计入 `file_expire`，从 `expires_at` 计时。进入清理阶段后，仅在 `delete_after` 已到且仍可重试时计入 `file_gc`，从该删除期限计时。`file_reconcile` 只统计存储清单核对中已发现且保留租约记录的残留对象和分片上传，各自按独立任务键计数，从 `available_at` 计时。每日扫描本身和未发现的残留不计入积压。

自动化的 `queued` 统计当前候选。事件队列按活跃项目中的每条启用规则取游标后的首个匹配事件，因此每条规则最多贡献一条，等待时间从该事件的 `occurred_at` 起算。五种调度队列复用工作进程的候选和已处理记录判定，按已到期的调度项或未完成批次计数，基于 `scheduled_for` 计算等待时间。两者均包含尚未认领的候选，按完整任务键关联租约以避免重复。选中的调度队列共用一次活跃探测，仅选中 `automation_collection` 时才查未完成批次。仅对活跃队列查询候选，空闲队列合并查询租约。

默认只导出全库指标。需要区分租户时，在观测进程启动前设置 `ONES_WORKER_METRIC_TENANTS`，按顺序用英文逗号分隔最多 16 个不同的租户 ID。标签 `tenant_slot` 取从 `1` 开始的序号，其余租户合计为 `other`。标签不包含租户 ID。保持同一轮压测的映射顺序不变。同一队列和状态下，各槽位含 `other` 的数量之和等于全库数量，等待时长取各槽位最大值。

[多租户压测](../perf/multi-tenant-benchmark.md) 的造数报告已按租户顺序排列。可在 PowerShell 中按以下方式配置已连接 OTLP 接收端的观测进程。

```powershell
$seed = Get-Content -Raw -Encoding utf8 -LiteralPath m10-seed.json | ConvertFrom-Json
$env:ONES_WORKER_METRIC_TENANTS = $seed.tenants.tenantId -join ','
$env:ONES_OTEL_ENABLED = 'true'
ones run-workflow-jobs
```

在指标后端查询 `ones.worker.tenant.backlog.count`，以 `tenant_slot="1"`、`queue="record_import"`、`outcome="queued"` 查看 `$seed.tenants[0]` 的导入积压。查询相应的等待时长时使用相同的槽位与队列，去掉 `outcome`。
