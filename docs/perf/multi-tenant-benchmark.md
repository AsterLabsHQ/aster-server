# 多租户压测

`M` 和 `M10` 使用相同的全库目标。两者都有 1,000 名成员、20 个空间、200 个项目、200,000 条工作项，最大项目包含 50,000 条工作项。`M10` 将这些数据分配到 10 个组织，每个组织 20 个项目、2 个空间、100 名成员。租户内的成员 ID 和项目 ID 可以相同。

单租户混合读写见 [SQ6 压测](sq6.md)，搜索延迟见[密集查询压测](search-dense-400ms.md)。

## M10 数据分配

| 数据 | 首个组织（热点） | 其余每个组织 | 全库 |
| --- | ---: | ---: | ---: |
| 工作项 | 60,500 | 15,500 | 200,000 |
| 启用自动化的项目 | 5 | 5 | 50 |
| 自动化规则 | 10 | 10 | 100 |
| 计划行 | 200 | 200 | 2,000 |
| 全景视图来源 | 10 | 10 | 100 |
| 层级关系 | 134 | 120 | 1,214 |
| 节点排期快照 | 67 | 60 | 607 |
| 成员通知 | 100,000 | 100,000 | 1,000,000 |

每个组织的首个项目承载树形、排期和详情查询。热点组织的首个项目有 50,000 条工作项，其余组织各有 5,000 条。各组织将余下的 10,500 条分配到另外 19 个项目。每个组织的前 5 个项目各启用两条自动化规则。

树形夹具在每个组织保留一个有 80 个子项的父项，按 50 和 30 条分两页读取。普通父项各有两个子项，热点组织有 27 个普通父项，其余组织各有 20 个。首屏读取 20 个根，展开两层。每对子项中的一个保存节点排期。单租户 M 档仍按 50 个根、每个普通父项 18 个子项读取，评估延迟时需同时查看实际返回行数。

各组织拥有独立的认证凭据、应用、视图、仪表板和图表，确保每种身份都能在本组织执行完整场景。上述全库目标保持一致，按组织创建的配置行和随工作项分布随机生成的评论等派生行数在两档之间会有差异。

## 在独立数据库复现

先将 `ONES_DATABASE_URL` 指向可重建的 PostgreSQL 17 专用库 `ones_bench`。**造数命令会重建该库的 public schema。** 压测使用确定性测试凭据，数据库和本地 HTTP 服务须与生产环境隔离。

以下 PowerShell 示例以固定种子生成一次数据，随后逐个租户执行 HTTP 读取。

```powershell
$seed = ones bench-seed --scale=M10 --seed=42 | ConvertFrom-Json
if ($LASTEXITCODE -ne 0 -or !$seed.verificationPassed -or $seed.tenants.Count -ne 10) {
    throw "Benchmark seed failed"
}
$seed | ConvertTo-Json -Depth 10 | Set-Content -Encoding utf8 -LiteralPath m10-seed.json
foreach ($tenant in $seed.tenants) {
    ones bench-run --tenant=$($tenant.tenantSlug) --scenarios=http_project_list_page1,http_record_detail_and_history --out-dir=reports
    if ($LASTEXITCODE -ne 0) { throw "Read failed for $($tenant.tenantSlug)" }
}
```

造数报告的 `rowCounts` 和 `checksum` 对应全库，`tenants` 给出各租户标识、行数和校验摘要。使用同一版本与种子重新造数时，比较这三项，排除耗时和内存占用。仅验证现有数据可执行 `ones bench-seed --verify-only`。

## 请求与指标的范围

- `bench-run` 和 `bench-write` 在多租户库中要求显式指定 `--tenant=SLUG`。未指定或找不到该组织时，命令在发送请求或启动写入前失败。单租户库可以省略该参数。快捷命令 `bench-fast` 默认重建 S 档，`--skip-seed` 也要求单租户库。`--sq6-signoff` 需要独立的 SQ6 数据。
- 每个 HTTP 请求都以组织 slug 生成 Host，如 `bench-m10-s42-t02.bench.integration.test`。同一租户清单提供管理员、受限成员或应用的凭据及目标资源。HTTP 服务在进程内监听回环地址，无需配置外部 DNS。
- 例如 `ones bench-write --tenant=bench-m10-s42-t02 --scenarios=single_project_50w --single-writers=4 --out-dir=reports` 通过服务层向所选租户写入，写入量与对账按该租户统计。后台工作进程仍从共享队列领取任务。各进程分别使用自己的并发和连接池预算，开展并发对照时应在各租户间分配既定的总负载。
- `--out-dir` 按租户生成 Markdown 和 JSON 文件，同一天的重复试验请换目录或指定不同的 `--output` 前缀。读取报告的行数对应本租户，数据库大小对应全库。检查每个身份的错误数和延迟，单看命令退出码无法判断是否满足预算。
- `--compare` 只接受相同租户、规模和种子的读取报告。对比数据库或角色的 JIT 设置时，分别用新进程连接同一份已还原的数据，核对两份报告中的 `machine.jit`。该值表示连接默认设置，单条业务事务内的本地设置可能不同。
- 写入报告中，Webhook 和渠道投递的待处理数覆盖所选租户的所有项目，包括等待重试的投递。锁等待从 `pg_stat_activity` 和 `pg_locks` 按当前数据库采样，`lockSampleScope` 为 `database`，其中可能包含其他租户的会话。

## 采集共享数据库的队列指标

`bench-*` 命令在初始化遥测前返回，不注册队列指标。按[队列归属](../arch/background-jobs.md#积压采集与告警)在各采集进程启用 OTLP，记录其资源和工作进程配置。启动前在各进程设置相同的租户顺序。

```powershell
$seed = Get-Content -Raw -Encoding utf8 -LiteralPath m10-seed.json | ConvertFrom-Json
$env:ONES_WORKER_METRIC_TENANTS = ($seed.tenants.tenantId -join ',')
$env:ONES_OTEL_ENABLED = 'true'
```

按上述顺序，`tenant_slot="1"` 对应 `$seed.tenants[0]`，直到槽位 `10`。未列出的租户归入 `other`。同一轮保持配置顺序不变。默认未配置租户列表时只导出全库快照。

| 含义 | 租户指标 | 全库指标 | 在同一实例与采样时间下核对 |
|---|---|---|---|
| 数量 | `ones.worker.tenant.backlog.count` | `ones.worker.backlog.count` | 同一 `queue`、`outcome` 下对全部槽位含 `other` 取 `sum` |
| 最老到期任务的等待秒数 | `ones.worker.tenant.backlog.oldest_due_age_seconds` | `ones.worker.backlog.oldest_due_age_seconds` | 同一 `queue` 下对全部槽位含 `other` 取 `max` |

同库各实例看到同一份积压，避免跨实例求和。查看投递队列的积压总数时选 `outcome="queued"`，其中已包含运行中和等待重试的投递，不能再加上 `running` 和 `retry_pending`。`ones.worker.runs`、`ones.worker.execution.duration` 和 `ones.worker.retries` 仍按全局口径统计，没有租户维度。各队列到期时间及统计边界见[按租户观察队列](../arch/background-jobs.md#按租户观察队列)。
