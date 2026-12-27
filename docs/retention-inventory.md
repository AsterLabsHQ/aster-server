# 数据保留只读盘点

[盘点脚本](../scripts/retention-inventory.sql) 在一个 PostgreSQL 17 可重复读、只读事务里统计现存数据。它不创建表、不写入任务、不归档、不重放、不清理。每次运行生成一份 JSON Lines 文件，调度和历史文件保管由调用方负责。

## 运行

从 Server 仓库根目录运行，保留脚本和 `scripts/retention` 的相对位置。用 libpq 服务配置或环境变量选择已授权的数据库。盘点需要读取完整的业务模式及引用它的外键表，建议在隔离副本上使用已有的只读身份。无需给在线角色增加权限。脚本设置 `row_security=off`，如果行级策略会过滤当前身份的查询，PostgreSQL 会报错并终止盘点。它不会为调用方绕过策略。

```sh
psql -X -v ON_ERROR_STOP=1 -f scripts/retention-inventory.sql > inventory.jsonl.part
```

默认使用 `public` 模式和事务开始时间。每日固定在同一 UTC 时点采集方便对比。下面按指定时间计算窗口，便于用同一份静态副本复核边界。

```sh
psql -X -v ON_ERROR_STOP=1 -v inventory_schema=public -v as_of=2026-12-12T00:00:00Z -f scripts/retention-inventory.sql > inventory-20261212.jsonl.part
```

- 只选择可信、独立的 Aster 应用模式。脚本读取其中除 `schema_migrations` 和 `runtime_grant_checksums` 外的普通表，包括新加入的表。当前基线使用普通表。若以后引入分区或新的间接租户关联，应先补充归属规则和测试。
- 每次使用新的输出路径，限制文件读取权限。输出含租户 ID 和规模信息，不含业务正文、密钥、收件人或回调地址。仅在进程以 0 结束、首行是 `snapshot`、末行是同一 `as_of` 的 `complete` 时接纳该文件。权限不足、超时、中断或缺表产生的残缺结果应丢弃。
- `observed_at` 是取样时间，`as_of` 只控制年龄和窗口计算。改动时钟无法回到过去，当前状态和物理文件大小不会随之倒退。用每天保管的成功快照比较存量，不能据此推断两次采集之间已消失的行。
- [逐表统计](../scripts/retention/tables.sql) 需要全表扫描、外键核对和聚合。大库先在副本评估耗时、临时空间和复制延迟，沿用现场的查询超时与资源限制。长事务会延长旧版本保留时间，避免并发重复盘点。

## 读结果

| `kind` | 每行表示 | 关键字段 |
|---|---|---|
| `snapshot` | 本次盘点的范围和时钟 | `schema`、`observed_at`、`window_start`、`as_of`、`read_only`、`isolation`、`deletion_enabled=false` |
| `relation` | 一张物理表，跨租户只记一次 | `table_bytes` 含 TOAST，`index_bytes` 另计，`total_bytes` 为合计。文件大小可能受并发写入影响 |
| `table` | 每表、每租户的现存行，包含零行分组 | `rows`、`row_bytes`、新增、最近更新和外键引用统计。没有可靠证据时用 JSON `null` |
| `detail` | 需要核对的非空专项分组 | `table`、`tenant_id`、`metric`、`rows`、`row_bytes`，部分分组带等待秒数。下文已覆盖的分组没有命中时省略该行 |
| `complete` | 只读事务提交成功 | `as_of` 与首行一致 |

租户按 `tenant_id` 分组，租户表使用自身 ID。跨空间事件授权沿原 outbox 归属，登录票据沿登录事务归属。账号级、平台级、无租户的账号设置、共享 Kafka 位点和隔离消息、无租户关联的媒体暂存均单列为 `tenant_id=null`。不能把这些行摊给每个组织或由单租户推进共享位点。

`row_bytes` 是当前整行 `pg_column_size` 的合计，便于按租户比较，不含完整页开销、索引、膨胀和外置存储成本。不要与物理量重复相加，也不能把它当作清理可以立即释放的磁盘容量。

**日窗口**为 `(as_of − 24 小时, as_of]`。每组行数都有对应的 `*_row_bytes`。

- `added_rows` 以 `added_clock` 指明的业务时间为准，优先使用创建时间，事件可用发生时间，回执可用处理、认领或签发时间。`message_quarantine` 使用 `failed_at`。它反映仍然存在的记录，迟到事件按原时间归属。
- `changed_rows` 以 `changed_clock` 标明的更新时间估算最近更新的行数，通常用 `updated_at`，字段时钟用 `changed_at`。有创建时间时仅计更新晚于创建的行。同一行多次修改只计一次，新增后又更新会同时命中两项。缺少相应时钟时返回 `null`，例如搜索片段只能比较存量，无法从单次快照还原覆盖次数。
- `fk_referenced_rows` 表示被任一外键引用的父行数，按完整键匹配，同一行只计一次，包含级联和置空关系。此项覆盖所有年龄，不能直接从过期量里扣除。业务逻辑引用、调查留置和冷归档校验没有统一凭据，`deletable_rows` 和 `deletable_row_bytes` 始终为 `null`。盘点不签发删除许可。

## 需复核的指标

[审计、事件和通知](../scripts/retention/events.sql) 按以下规则分组。只有同一租户的四种通知分组互斥，其他专项可能相互重叠。

| 指标 | 含义 |
|---|---|
| `archive_unverified_90d`、`past_365d` | 严格超过 90 天的审计均待核验，后者为其中超过 365 天的部分。线上无归档校验凭据。被引用、调查留置或仍供授权判断的行继续保留 |
| `template_replay_hold_90d` | 仍有模板应用回执关联的过期审计，回放需要原主体和运行参数证据 |
| `past_30d_held` | 严格超过 30 天的事件和消息。`event_outbox`、`space_event_outbox` 和 `event_log_positions` 按 `occurred_at`，`message_outbox` 按 `created_at`，`message_relay_queue` 按 `published_at` 计算。客户补拉和手动重投仍各有独立的 7 天窗口 |
| `unread_held`、`read_within_90d` | 全部未读长期保留。已读按读取与最近合并时间的较晚者计算，恰好 90 天仍受保护 |
| `read_past_90d_action_hold`、`read_past_90d_review` | 超窗已读中，动作凭据、评审事项、审批待处理或状态缺失先保留。其余只进入人工复核范围，操作资格仍须由领域核实 |

[任务、回执与固定版本](../scripts/retention/jobs.sql) 另列以下指标。

- `pending`、`terminal` 按各领域状态、结束或释放时间统计。`message_relay_queue` 中未发布的消息也属于在途，等待时间从 `created_at` 算起。`oldest_pending_seconds` 按最早的有效创建、发生、启动、排队、接受或认领时间计算，缺少可靠时间为 `null`。`oldest_due_seconds` 仅对投递按已到期的下一次尝试时间或最近到期时间计算。导入未排队为 `unqueued`，智能体租约释放但未确认进程停止为 `unconfirmed_stop`。
- `failed_replay_candidate` 只计最近一次失败完成时间落在闭区间 `[as_of − 7 天, as_of]` 的 Webhook 投递。实际重投还要检查订阅和当前权限。渠道投递不适用此入口。
- `dead_letter` 为已阻塞的任务租约。另列 `leased`、`backoff`、领域 `blocked` 和路由 `circuit_open`。队列重试和任务结果不能合并计数。
- `active_idempotency` 按保留中的幂等键、项目创建回执和智能体回执三张专用表全量计。`embedded_idempotency` 单列空间申请、导入提交、节点意图和上传记录中带幂等键的业务行，字节计算覆盖整行。配置历史、撤销和幂等凭据均不压缩。
- `peer_config_reference` 按跨空间字段绑定数计，`peer_config_pinned` 按租户、对端项目和实际命中的修订去重。已撤销关系仍可保留历史引用。

## 回归验证

测试环境需要 Perl 和 `sha256sum`。脚本仅将 CRLF 转为 LF，使用同一份 SQL 文件计算摘要并执行基线。

仅在一次性 PostgreSQL 17 测试集群，从仓库根运行 `sh scripts/retention/test/run.sh`。测试初始化需要创建测试库的权限并能切换测试角色。它创建独立数据库、在同一事务中安装基线并写入账本、插入双租户合成数据，以 `pg_read_all_data` 身份执行两轮只读统计，随后在测试库启用行级策略验证部分可见时会失败。测试库跟随测试集群销毁。日常盘点只运行上方的 SQL 入口。
