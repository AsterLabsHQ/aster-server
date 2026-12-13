# 后台任务运行契约

`run-workflow-jobs` 运行节点意图、跨项目节点启动、流程升级、类型复用、跨空间同步、分批导入和定期维护。设为 inline 的 `serve` 和独立进程使用相同的 [工作流构造函数](../../internal/server/worker/workflow.go)。[队列运行器](../../pkg/jobrunner/runner.go) 负责轮询、退避和退出时等待在途任务完成。`run-automation` 为六个调度队列各开一个循环。`deliver-events` 独立运行 Webhook 和通知渠道，各自使用四个并发循环。

`run-file-jobs` 独立运行 `file_open`、`file_seal`、`file_verify`、`file_expire`、`file_gc` 五个队列。存储操作在数据库事务外执行，结算同时检查会话修订和有效租约。整件校验按字节数除以 `ONES_FILES_VERIFY_MIN_BYTES_PER_SECOND`（默认 10 MiB/s）向上取整到秒，再加 30 秒。认领时确定截止时间，以会话到期为上限。续租始终传入同一截止时间，回读提前结束以保留结算时间。其余队列继续使用进程预算。`file_reconcile` 在启动时及其后每 24 小时核对账目和存储清单。技术失败上限四次，清理死信保留用量。详见[附件部署和对账](../attachment-storage.md)。

`run-media-jobs` 独立运行 `media_process` 和 `media_cleanup`。每次尝试通过双向 TLS 访问独立的 gVisor 启动器。提交派生物清单和用量后，在同一事务的最后用 `Complete` 复核令牌。撤销、超时或失租的产物不对外可见。详见[媒体处理与验收](../media-processing.md)。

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

### 按租户观察队列

`serve`、`run-workflow-jobs`、`run-file-jobs`、`run-automation` 和 `deliver-events` 通过 OpenTelemetry 导出同一数据库的积压快照。每次采集在一个只读可重复读事务内完成，所有队列共用 PostgreSQL 在首次查询时给出的 `statement_timestamp()`。空队列报告零，探测失败或超过两秒时跳过本次采集。多个进程观测同一数据库时，选定一个实例对账。

| 全库指标 | 按租户槽位的指标 | 含义 |
|---|---|---|
| `ones.worker.backlog.count` | `ones.worker.tenant.backlog.count` | 按 `queue` 和 `outcome` 统计数量。积压 `queued` 包括未来任务和运行中的任务，可能与 `running`、`retry_pending`、`dead_letter` 重叠。`circuit_open` 统计熔断中的投递目标。 |
| `ones.worker.backlog.oldest_due_age_seconds` | `ones.worker.tenant.backlog.oldest_due_age_seconds` | 按 `queue` 取当前时间距最早到期且尚未完成任务的秒数。到期后仍在运行的任务继续计时。未来到期、已终结、死信、过期导入及待审批的类型复用不计。 |

等待时间从当前轮次的计划执行时间算起。流程升级和导入使用 `available_at`，导入最早从入队时算起。跨项目启动使用 `ready_at`，节点意图、跨空间同步、类型复用和投递使用 `next_attempt_at`。Webhook 和通知渠道投递在认领时将本轮到期时间保存在 `last_due_at`，等待时间延续到投递完成或重新排期。同代任务失败退避后取业务时间与租约重试时间的较晚者。到期任务可能还需等待锁、配额或熔断恢复。

文件任务按租户、项目、上传 ID 和阶段关联租约。`file_open`、`file_seal`、`file_verify` 从 `stage_due_at` 计时，认领和续租更新的 `job_ready_at` 只用于轮询。会话过期后仅计入 `file_expire`，从 `expires_at` 计时。进入清理阶段后，仅在 `delete_after` 已到且仍可重试时计入 `file_gc`，从该删除期限计时。`file_reconcile` 只统计存储清单核对中已发现且保留租约记录的残留对象和分片上传，各自按独立任务键计数，从 `available_at` 计时。每日扫描本身和未发现的残留不计入积压。

自动化的 `queued` 统计当前候选。事件队列按活跃项目中的每条启用规则取游标后的首个匹配事件，因此每条规则最多贡献一条，等待时间从该事件的 `occurred_at` 起算。五种调度队列复用工作进程的候选和已处理记录判定，按已到期的调度项或未完成批次计数，基于 `scheduled_for` 计算等待时间。两者均包含尚未认领的候选，按完整任务键关联租约以避免重复。没有启用的调度规则和未完成批次时，采集跳过调度源查询。

默认只导出全库指标。需要区分租户时，在观测进程启动前设置 `ONES_WORKER_METRIC_TENANTS`，按顺序用英文逗号分隔最多 16 个不同的租户 ID。标签 `tenant_slot` 取从 `1` 开始的序号，其余租户合计为 `other`。标签不包含租户 ID。保持同一轮压测的映射顺序不变。同一队列和状态下，各槽位含 `other` 的数量之和等于全库数量，等待时长取各槽位最大值。

[多租户压测](../perf/multi-tenant-benchmark.md) 的造数报告已按租户顺序排列。可在 PowerShell 中按以下方式配置已连接 OTLP 接收端的观测进程。

```powershell
$seed = Get-Content -Raw -Encoding utf8 -LiteralPath m10-seed.json | ConvertFrom-Json
$env:ONES_WORKER_METRIC_TENANTS = $seed.tenants.tenantId -join ','
$env:ONES_OTEL_ENABLED = 'true'
ones run-workflow-jobs
```

在指标后端查询 `ones.worker.tenant.backlog.count`，以 `tenant_slot="1"`、`queue="record_import"`、`outcome="queued"` 查看 `$seed.tenants[0]` 的导入积压。查询相应的等待时长时使用相同的槽位与队列，去掉 `outcome`。
