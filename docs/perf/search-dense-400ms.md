# Dense work-item search

## Benchmark

[The PostgreSQL benchmark](../../internal/server/global_search_benchmark_test.go) creates 20 spaces, 200 projects, 1,000 members and 200,000 work items. The largest project has 50,000 items. The benchmark builds the index, checks the document counts and measures a single-project rebuild on 10,000 items.

Run the scenarios on a disposable PostgreSQL 17 instance using the [package test target](../../Makefile).

```sh
make test-pkg PKG=./internal/server RUN=TestGlobalSearchRoughPerformanceOnPostgres
make test-pkg PKG=./internal/server RUN=TestGlobalSearchUnauthorizedIsolationAndPinyinOnPostgres
```

The first test warms each scenario five times and records 40 samples. Review p50, p95, p99 and timeout counts separately. Use the following targets to evaluate each run.

| Query | Scope | Target p95 |
| --- | --- | ---: |
| `容量密集` | First page, all categories and work items alone | 400 ms |
| `接口评审`, `连通依赖证据`, `检索批注意见` | Title, description and comment searches | 400 ms |
| `接口`, `jkps` | Short title and pinyin suggestions | 150 ms |

Set `ONES_SEARCH_BENCH_EXPLAIN=1` to log query plans. The second test exercises unauthorized projects, substring matches and pinyin searches. Compare visible results, cursors and counts as well as latency.

## Query execution

[Search mode selection](../../internal/data/query/search/service.go) uses the requested scopes, query length and caller. [Work-item SQL](../../internal/data/query/search/records_sql.go) materializes the authorized projects and evaluates disjoint score groups in descending order.

1. Exact titles score 5 and title prefixes score 4. A prefix search can use the first two characters and the `search_documents_title_prefix` index.
2. Other title substrings score 3. Pinyin-only title matches score 2.
3. Description and comment matches score 1 when the title does not match. The remaining-tier probe checks which groups have candidates before fetching additional rows.

For title hits, the query groups record IDs by project. It reads records and field clocks in batches, applies visibility and lifecycle filters, and combines the results by record ID. Recency uses only changes the caller can see. The page query asks for one extra row to determine whether there is another page. The count is capped independently of the page size.
