# SQ6 单租户混合负载

[数据规模](../../tools/bench/scale.go)为 20 个空间、1,000 名成员、50 个项目、200 万条工作项，每名成员有 1,000 条通知。[混合负载](../../tools/bench/sq6_mixed.go)每次只运行一个场景。

| 场景 | 项目范围 | 工作项数 | 默认并发数 |
| --- | --- | ---: | ---: |
| `single_project_50w` | 最大项目 | 500,000 | 50 |
| `multi_project_200w` | 全部 50 个项目 | 2,000,000 | 200 |

## 准备独立数据库

使用专用 PostgreSQL 17 实例。将 `ONES_DATABASE_URL` 指向可丢弃的 `ones_bench` 数据库。下列[播种命令](../../tools/bench/seed.go)重建 `public` schema，执行基线安装并验证数据。

```sh
ones bench-seed --scale=SQ6 --seed=42
```

断开压测库的所有连接，连接 `postgres` 库，将验证通过的数据封存为模板。

```sql
ALTER DATABASE ones_bench RENAME TO ones_bench_sq6_seed;
ALTER DATABASE ones_bench_sq6_seed ALLOW_CONNECTIONS false;
CREATE DATABASE ones_bench TEMPLATE ones_bench_sq6_seed STRATEGY FILE_COPY;
```

## 运行场景

在第一份克隆上运行单项目场景。

```sh
ones bench-write --sq6-signoff --scenarios=single_project_50w --duration=60s --drain-timeout=30m --output=single
```

多项目场景也要求全新克隆。保存报告后，在专用实例上移除已使用的 `ones_bench` 克隆，重新执行上面的 `CREATE DATABASE` 语句，再运行以下命令。

```sh
ones bench-write --sq6-signoff --scenarios=multi_project_200w --duration=60s --drain-timeout=30m --output=multi
```

## 负载和对账口径

各线程调用实际业务服务查询列表、读取详情、创建工作项、更新标题、分配负责人和评论提及。写操作生成唯一请求 ID，本轮记录事件自动化和订阅投递的结果。端到端的生成、租约、实时授权、拉取游标和数据库确认使用实际业务入口。Webhook 的接收端为进程内记录器，正常返回 204。

以成功操作返回的资源 ID 和请求 ID 生成预期审计清单，再用规则版本及指定收件人生成预期自动化和通知清单。分别对比审计、Outbox、拉取、投递和通知的标识及坐标，检查额外、缺失、重复、错序、错误收件人、终态和水位。客户拉取使用真实不透明游标，每项目独立校验顺序。Webhook 按订阅和事件标识对账，允许传输顺序变化。读写性能分别统计。锁等待统计为每 100 ms 的观测样本，连接池等待包含业务请求与同池后台任务。

[数据量](../../tools/bench/sq6_fixture_test.go)、[混合读写](../../tools/bench/sq6_mixed_test.go)、[投递](../../tools/bench/sq6_delivery_test.go)和[逐条对账](../../tools/bench/sq6_reconcile_test.go)各有对应的回归用例。
