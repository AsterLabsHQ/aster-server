# 后台任务运行契约

`run-workflow-jobs` 运行节点意图、跨项目节点启动、流程升级、类型复用、跨空间同步、分批导入和定期维护。设为 inline 的 `serve` 使用相同的任务组。`run-automation` 为六个调度队列各开一个循环。`deliver-events` 独立运行 Webhook 和通知渠道，各自使用四个并发循环。

## 租约和失败

业务表保存任务内容与终态。`background_job_leases` 按队列、租户、作用域和任务代次登记当前认领令牌、过期时间、重试次数和死信状态。默认租约 45 秒，每 15 秒续期。超时后新 Worker 可认领，原 Worker 的旧令牌无法提交业务结果。

认领短事务结束后才进入领域事务。领域事务按既有项目、空间和工作项顺序加锁，提交前核验租约。正常等待可释放租约，技术失败在独立事务记账。需要同时写业务终态的失败，先按领域锁序取锁，再校验令牌并原子写入死信。导入在项目锁繁忙时可以先登记死信并释放名额。维护任务在项目锁可用后补记终态与完成事件。

Webhook 和通知渠道以持久化的上次认领时间轮转租户及端点。单租户按队列最多两个在途，单端点一个。端点连续三次传输超时后暂停一分钟，之后允许一个探测。重放可能重复投递，接收侧以投递标识去重。有效 Webhook 订阅上限为每个安装 32 个、每个项目 64 个。未完成导入上限为每个安装 40 个、每个项目 20 个。

## 停机和监控

收到 SIGTERM 后停止新认领。在途任务继续执行至停机期限，进程保留短时结算窗口记录失败和退避。强制取消后，超出总停机预算的尝试由租约过期机制接管。可通过 `ONES_WORKER_ATTEMPT_TIMEOUT`、`ONES_WORKER_POLL_INTERVAL` 和 `ONES_WORKER_SHUTDOWN_TIMEOUT` 配置，值使用 Go duration 格式。停机预算默认是单次执行期限加 4 秒，部署终止期限应覆盖这段时间以及 HTTP 排空时间。

`ones.worker.execution.duration`、`ones.worker.runs` 和 `ones.worker.retries` 记录执行和重试。`ones.worker.backlog.count` 按队列和持久化状态报告显式队列积压、租约、待重试、死信和开放的投递熔断。`ones.worker.runnable_observed` 报告各自动化队列最近一次成功轮询是否找到可运行任务。`runnable_observed` 的值为 0 或 1。指标的标签使用队列和有限状态。

部署前执行 `migrate`，再以迁移角色执行 [运行时授权脚本](../../deploy/postgres/provision-runtime.sql)。架构门禁登记租约表和轮转表的写归属，锁位点收录于 [SQL 显式锁位点索引](lock-and-cursor-inventory.md)。
