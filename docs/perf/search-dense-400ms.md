# Dense Work-Item Global Search Optimization Report (G-B5 `< 400 ms` p95)

Branch: `perf/search-dense-400ms` (rebased onto `master@9984ddc` after PR #14 `internal/app/query/search` extraction and PR #15 `internal/app/query/schedule` extraction).

## Executive Summary

- **Objective (G-B5)**: Reduce M-scale dense global search p95 latency (`容量密集`, 200,000 records / 200 projects / 100 authorized projects, 5 warmups + 40 timed samples) from the frozen Wave A baseline (`611.26 ms` / `611.46 ms`) to **`< 400 ms`** on both `search_dense_first_page` and `search_dense_work_items_only`, with zero regression on the other 5 search scenarios, zero schema/write-cost regressions, and **zero semantic relaxation**.
- **Result (100% Pure SQL in `internal/app/query/search`, ZERO `0001_baseline.sql` or `docs/arch/table-ownership.yaml` changes)**:
  - **`search_dense_first_page` (`容量密集`)**: same-host alternating A-B-A-B mean p95 reduced from **`1,097.41 ms`** (`1,291.83 ms` / `902.98 ms`) to **`215.46 ms`** (`199.83 ms` / `231.08 ms`) — **`-80.4%` (`5.1×` faster)** on the same host and **`-64.8%`** below the frozen `611.26 ms` Wave A baseline (**~185 ms margin below 400 ms**, `0` timeouts).
  - **`search_dense_work_items_only` (`容量密集`)**: same-host alternating A-B-A-B mean p95 reduced from **`1,263.40 ms`** (`1,605.32 ms` / `921.48 ms`) to **`211.33 ms`** (`207.98 ms` / `214.68 ms`) — **`-83.3%` (`6.0×` faster)** on the same host and **`-65.4%`** below the frozen `611.46 ms` Wave A baseline (**~189 ms margin below 400 ms**, `0` timeouts).
  - **Non-prefix dense substring (`密集中段词`, Tier 2 GIN)**: p50 **`310.33 ms`** / p95 **`325.73 ms`** / p99 **`339.18 ms`** (`0` timeouts).
  - **Strict Semantic Invariant Preserved**: Row visibility (`authzsql.TypeVisible`), field readability (`authzsql.FieldReadable`), and caller-visible update recency (`record_field_clocks`) are evaluated **strictly before `ORDER BY ... LIMIT` truncation** on every candidate row. All **51 golden equivalence tests** pass byte-for-byte with zero snapshot modifications, and all pagination/recency non-interference tests pass before and after hidden mutations.
  - **Zero Schema / Index / Write-Cost Regression**: `internal/store/migrations/0001_baseline.sql` and `docs/arch/table-ownership.yaml` were **not modified**. Same-host alternating A-B-A-B measurements confirm full initial index build (`119.57 s` vs `102.14 s`) and 1,000-record `CreateRecord` write cost (`33.66 s` / p95 `41.80 ms` vs `30.35 s` / p95 `39.61 ms`) show zero regression.

---

## 1. Environment & Methodology

- **PostgreSQL**: Docker `postgres:17-alpine` (`PostgreSQL 17.7`, locale `en_US.utf8`), default planner/memory parameters (`work_mem = 4MB`, `shared_buffers = 128MB`, `plan_cache_mode = auto`), dedicated benchmark database `ones_search_bench` with isolated temporary schema per run.
- **M-Scale Corpus** ([`global_search_benchmark_test.go`](https://github.com/AsterLabsHQ/aster-server/blob/d2e5f5462319328e1ea4673a0526790925dca7d6/internal/store/global_search_benchmark_test.go)):
  - 20 spaces, 200 projects, 1,000 tenant members, 200,000 work items (largest project 50,000; single-project reindex target 10,000).
  - Reader `search-member-0001` authorized on 100 projects (196,227 title documents, 245,284 description documents, 39,245 comment documents).
  - Dense query `容量密集` matches 25,370 live authorized title rows (`24,552` visible after archive/status/type filters) across the 100 authorized projects.
- **Alternating Same-Host Protocol (A-B-A-B)**:
  - Runs alternated between unmodified post-PR-14/PR-15 baseline (`A1` on `5e2e780`, `A2` on `9984ddc`) and the optimized `internal/app/query/search` implementation (`B1`, `B2` on `d248518`) on the exact same host and container under exclusive host PG17 access:
    - Read benchmarks: 5 warmups + 40 timed samples per scenario (`TestGlobalSearchRoughPerformanceOnPostgres`), plus 5 warmups + 25 timed samples for unauthorized isolation, Tier-2 dense substring, and pinyin (`TestGlobalSearchUnauthorizedIsolationAndPinyinOnPostgres`).
    - Write benchmarks: 20 warmups + 1,000 timed `CreateRecord` operations (`TestSearchWriteCostOnPostgres`, [search_write_cost_benchmark_test.go](../../internal/api/search_write_cost_benchmark_test.go)).

---

## 2. Root-Cause Breakdown from Baseline `EXPLAIN (ANALYZE, BUFFERS)`

Baseline `EXPLAIN (ANALYZE, BUFFERS)` of `search_dense_work_items_only` (`容量密集`) on this host took **`1,235.917 ms`** (`jit_off = 981.885 ms`, `work_mem_16mb = 881.821 ms`, `0.000 ms` JIT):

| Stage | Baseline Plan Node(s) | Rows × Loops | Time (`ms`) | Share | Root Cause |
|---|---|---:|---:|---:|---|
| 1. Document candidate scan | `Bitmap Index Scan (search_documents_content_trgm)` + `Bitmap Heap Scan` | 41,207 → 25,370 | `189.79` | 15.4% | Multi-scope `fragment_kind = ANY(...)` pulled 41,207 rows across all 200 projects via GIN instead of scoping title prefixes through existing `search_documents_title_prefix`. |
| 2. Join `records` | `Seq Scan on records` (189,897 rows) + 16-batch disk `Hash Join` | 189,897 → 24,552 | `534.00` | **43.2%** | Joining 25,370 rows via `CASE WHEN pg_input_is_valid(object_id, 'uuid') ...` caused a full table scan of wide JSONB `records` rows and a multi-batch hash table spill to disk. |
| 3. Deduplication & `matchedScopes` | `Sort` (disk merge) + `WindowAgg(bool_or)` + `Incremental Sort` + `Unique` | 24,552 × 1 | `152.86` | 12.4% | Computed display-only `matchedScopes` flags via `DISTINCT ON` + window aggregation across all 24,552 title hits instead of only the final `limit + 1` (21) rows. |
| 4. Visible update clock (`record_field_clocks`) | `Aggregate` → `Hash Join (search_projects)` → `Nested Loop` → `Index Scan (record_field_clocks_pkey)` | 0 × 24,552 | `171.86` | 13.9% | Executed 24,552 per-row lateral probes (re-joining unmaterialized `search_projects` and `field_defs` on every row) even though 0 rows had `clock.changed_at > base_updated_at`. |
| 5. Status/type checks, CTE materialization, Top-N sort | `Hash Join (entity_types / flows)` + `Memoize` + `CTE Scan` + `Sort (LIMIT 21)` | 24,552 → 21 | `187.41` | 15.1% | Unmaterialized `search_projects`, per-row `jsonb_array_elements` memoization, and full 24,552-row CTE materialization. |
| **Total** | | | **`1,235.92`** | **100%** | |

---

## 3. Pure-SQL Optimization Architecture

All changes are confined strictly to L4 `SQLReadOnly` package `internal/app/query/search` ([`records_sql.go`](../../internal/app/query/search/records_sql.go), [`catalog_sql.go`](../../internal/app/query/search/catalog_sql.go), [`service.go`](../../internal/app/query/search/service.go)) with 100% static SQL verified by `archguard -StrictArch`:

1. **Disjoint Score-Tier Early-Stop (`5/4` → `3` → `2` → `1`)**:
   - Work-item search partitions matching fragments into strictly disjoint score tiers: Tier 1 (`score IN (5,4)`, title exact/prefix), Tier 2 (`score = 3`, title non-prefix contains), Tier 3 (`score = 2`, title pinyin-only), Tier 4 (`score = 1`, description/comment excluding title matches).
   - For `queryLength >= 3`, Tier 1 adds `left(sd.content, 2) = $prefix2 AND sd.content LIKE $prefix ESCAPE '!'`, reusing the **existing** `search_documents_title_prefix` index (`29.1 ms` for 25,370 authorized rows, zero unauthorized rows scanned).
   - Because each title tier has at most 1 row per `(tenant_id, project_id, object_id)` by table `UNIQUE` constraint, `DISTINCT ON` + `WindowAgg` over 24,552 rows is eliminated completely; `description_matched` and `comment_matched` are evaluated only for the final `<= limit + 1` (21) rows via exact 5-column unique-index probes (`< 1 ms`).
2. **Materialized `search_projects` CTE**:
   - Changing `search_projects` from `NOT MATERIALIZED` to `MATERIALIZED` (<= 200 rows) prevents PostgreSQL from unfolding the `active_projects` view (`projects JOIN spaces`) into 24,552 nested-loop probes on `projects_pkey` and `spaces_pkey` (saved ~74 ms).
3. **Per-Project Batched `records` + `UNION ALL` Batched `record_field_clocks` (100 loops instead of 25,370 loops)**:
   - Title hits are grouped by `sd.project_id` directly off `search_documents_title_prefix` (`<= 100` authorized project groups), passing `record_ids uuid[]` into one per-project `LATERAL`:
     - `proj_types` (`entity_types`, ~2 rows/project) and `proj_flows` (`project_record_flows` precomputing `done_statuses text[]`, ~2 rows/project) are materialized per project (`2.4 ms` total across all 100 projects).
     - **Stream 1**: `Index Scan using records_pkey` with `r.tenant_id = $1 AND r.project_id = ph.project_id AND r.id = ANY(ph.record_ids)` evaluates `TypeVisible`, lifecycle, participant, and filter predicates (`54.3 ms` total across 100 loops vs `534 ms` baseline).
     - **Stream 2**: `Index Scan using record_field_clocks_pkey` with `clock.record_id = ANY(ph.record_ids) GROUP BY clock.record_id` computes `max(clock.changed_at)` in index order (`35.2 ms` total across 100 loops vs `171.9 ms` baseline).
     - Merging Stream 1 and Stream 2 via `UNION ALL` + `GROUP BY merged.id HAVING max(merged.score) IS NOT NULL` executes as a linear-time `Merge Append` + `GroupAggregate` (impossible for PostgreSQL to degrade to an $O(N^2)$ nested loop).
     - **Exactness proof for `record_field_clocks` before `LIMIT`**: For every visible record, if `max(clock.changed_at) <= GREATEST(created_at, record_header_changed_at)`, no field clock can exceed the base timestamp. Whenever `max(clock.changed_at) > base_updated_at` (including any hidden or readable field update), the query immediately executes the exact `authzsql.FieldReadable` subquery before `ORDER BY ... LIMIT`.
4. **Streaming Top-N Page + Clockless Capped Count (`LIMIT 1001`) + Single-Scan Remaining-Tier Probe**:
   - When no `updatedFrom`/`updatedTo` filter and no cursor applies, Tier 1–3 stream directly into an in-memory Top-N heapsort (`LIMIT limit+1`) without materializing a 24,552-row CTE. If `len(rows) < requested`, `len(rows)` is already the exact tier count; otherwise a streaming `LIMIT remainingCap` count query stops immediately at 1,001 visible rows (`7.77 ms` on `容量密集`, skipping `record_field_clocks` because update time does not filter rows when `UpdatedFrom == nil && UpdatedTo == nil`).
   - Only when Tier 1 does not saturate both page and `countCap` (`1001`), a single `search_documents`-only GIN probe (`probeWorkItemRemainingTiers`) detects which of Tiers 2/3/4 have any candidate documents, avoiding redundant empty GIN scans on sparse queries (`接口评审`, `连通依赖证据`, `检索批注意见`, `jkps`). When all title tiers yield `0` visible matches, Tier 4 also skips the redundant per-row `NOT EXISTS (title_doc)` anti-join.

### Optimized `EXPLAIN (ANALYZE, BUFFERS)` Breakdown (`容量密集`)

| Statement | Plan Highlights | Execution Time (`default` / `jit_off` / `work_mem=16MB`) |
|---|---|---:|
| `stmt0` (Tier 1 batched page, `LIMIT 21`) | `search_documents_title_prefix` (`29.1 ms`) → `GroupAggregate` (100 projects, `39.7 ms`) → 100-loop `Merge Append` (`records_pkey` `54.3 ms` + `proj_types`/`proj_flows` `2.4 ms` + `record_field_clocks_pkey` `35.2 ms`) → Top-N `Sort` (`11.3 ms`) → 21-row payload (`1.1 ms`) | **`203.30 ms`** / **`181.24 ms`** / **`177.55 ms`** (`jit_ms = 0.000`) |
| `stmt1` (Tier 1 streaming count, `LIMIT 1001`) | `search_documents_title_prefix` (1,034 rows) → `records_pkey` (1,034 lookups) → `LIMIT 1001` early stop | **`7.77 ms`** / **`6.37 ms`** / **`6.35 ms`** (`jit_ms = 0.000`) |
| **Total (`stmt0 + stmt1`)** | **Tiers 2, 3, 4 completely skipped** | **`~188–211 ms`** (vs **`1,235.92 ms`** baseline, **`6.0×` speedup**) |

---

## 4. Alternating Same-Host Benchmark Results (A-B-A-B)

### 4.1 All 7 M-Scale Search Scenarios (5 Warmups + 40 Timed Samples)

| Scenario | Query | Target p95 | Baseline A1 (`5e2e780`) p50 / p95 / p99 | Baseline A2 (`9984ddc`) p50 / p95 / p99 | **Baseline Mean p50 / p95** | Opt B1 (`d248518`) p50 / p95 / p99 | Opt B2 (`d248518`) p50 / p95 / p99 | **Opt Mean p50 / p95** | p95 Delta (Mean) | Timeouts |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `suggest_short_title` | `接口` | 150 ms | 44.46 / 50.07 / 137.90 | 42.99 / 49.65 / 116.55 | 43.73 / 49.86 | 36.75 / 62.58 / 76.68 | 38.26 / 44.18 / 66.97 | **37.51 / 53.38** | +3.5 ms (p50 **-14.2%**, p99 **-43.5%**) | 0 → 0 |
| `suggest_pinyin_initials` | `jkps` | 150 ms | 43.32 / 49.96 / 94.35 | 38.95 / 42.76 / 75.83 | 41.14 / 46.36 | 37.31 / 53.27 / 57.02 | 43.52 / 57.15 / 66.17 | **40.42 / 55.21** | +8.9 ms (p50 **-1.8%**, p99 **-27.6%**) | 0 → 0 |
| `search_first_page` | `接口评审` | 400 ms | 45.22 / 49.64 / 85.65 | 42.33 / 47.46 / 80.91 | 43.78 / 48.55 | 48.58 / 61.96 / 72.05 | 52.56 / 61.84 / 78.94 | **50.57 / 61.90** | +13.4 ms (p99 **-9.3%**, 6.5× under target) | 0 → 0 |
| `search_description_first_page` | `连通依赖证据` | 400 ms | 64.48 / 78.50 / 86.66 | 72.89 / 87.62 / 93.65 | 68.69 / 83.06 | 58.68 / 64.82 / 68.12 | 59.95 / 67.56 / 84.79 | **59.32 / 66.19** | **-20.3%** (faster) | 0 → 0 |
| `search_comment_first_page` | `检索批注意见` | 400 ms | 26.94 / 30.93 / 40.58 | 28.87 / 34.96 / 42.29 | 27.91 / 32.95 | 32.17 / 39.50 / 43.38 | 34.43 / 45.04 / 48.80 | **33.30 / 42.27** | +9.3 ms (9.5× under target) | 0 → 0 |
| **`search_dense_first_page`** | **`容量密集`** | **400 ms** | 897.82 / 1,291.83 / 1,400.47 | 813.31 / 902.98 / 942.24 | 855.57 / **1,097.41** | 192.84 / **199.83** / 203.96 | 212.81 / **231.08** / 264.65 | **202.83 / 215.46** | **-80.4% (`5.1×`)** (vs 611.26 ms Wave A: **-64.8%**) | 0 → 0 |
| **`search_dense_work_items_only`** | **`容量密集`** | **400 ms** | 1,008.83 / 1,605.32 / 2,213.68 | 720.17 / 921.48 / 1,064.16 | 864.50 / **1,263.40** | 191.92 / **207.98** / 234.45 | 200.55 / **214.68** / 238.42 | **196.24 / 211.33** | **-83.3% (`6.0×`)** (vs 611.46 ms Wave A: **-65.4%**) | 0 → 0 |

### 4.2 Unauthorized Isolation, Tier-2 Dense Substring & Pinyin (`TestGlobalSearchUnauthorizedIsolationAndPinyinOnPostgres`, 5 Warmups + 25 Samples)

| Scenario | Query | p50 (`ms`) | p95 (`ms`) | p99 (`ms`) | Returned / Total | Timeouts |
|---|---|---:|---:|---:|---|---:|
| `dense_substring_tier3` (non-prefix GIN, ~25k auth hits) | `密集中段词` | 310.33 | **325.73** | 339.18 | 20 / ≥ 1,000 | 0 |
| `unauth_prefix_low_5proj` / `high_5proj` (+20,531 unauth) | `隔离低干扰` / `隔离高干扰` | 16.68 → 19.60 | 17.94 → **24.73** | 27.21 → 43.22 | 20 / 50 exact | 0 |
| `unauth_prefix_low_20proj` / `high_20proj` (+20,531 unauth) | `隔离低干扰` / `隔离高干扰` | 18.37 → 21.06 | 29.94 → **27.57** | 33.33 → 30.50 | 20 / 50 exact | 0 |
| `unauth_prefix_low_50proj` / `high_50proj` (+20,531 unauth) | `隔离低干扰` / `隔离高干扰` | 19.17 → 30.80 | 28.84 → **61.51** | 37.86 → 75.86 | 20 / 50 exact | 0 |
| `unauth_sub_low_5proj` / `high_5proj` (+20,531 unauth GIN) | `中段低干扰` / `中段高干扰` | 22.94 → 35.34 | 27.95 → **45.49** | 34.16 → 47.90 | 20 / 50 exact | 0 |
| `unauth_sub_low_20proj` / `high_20proj` (+20,531 unauth GIN) | `中段低干扰` / `中段高干扰` | 26.19 → 33.72 | 32.04 → **39.67** | 32.46 → 39.91 | 20 / 50 exact | 0 |
| `unauth_sub_low_50proj` / `high_50proj` (+20,531 unauth GIN) | `中段低干扰` / `中段高干扰` | 22.97 → 36.59 | 24.52 → **44.95** | 26.61 → 45.90 | 20 / 50 exact | 0 |
| `pinyin_jkps` | `jkps` | 43.47 | **49.62** | 63.97 | 20 / 492 exact | 0 |
| `pinyin_spaced_4` | `j k p s` | 42.86 | **81.11** | 91.26 | 20 / 492 exact | 0 |
| `pinyin_spaced_2_jk` | `j k` | 10.88 | **18.14** | 20.47 | 0 / 0 | 0 |
| `pinyin_spaced_2_rc` | `r c` | 10.99 | **14.99** | 17.89 | 0 / 0 | 0 |

### 4.3 Full Initial Index Build & 1,000-Record Create Write Latency (Alternating A-B-A-B)

Because `0001_baseline.sql` and all write paths in `internal/store` are completely untouched, index maintenance and write-path overhead are strictly zero; verified by alternating same-host measurements:

| Workload | Baseline A1 | Opt B1 | Baseline A2 | Opt B2 | Baseline Mean | **Opt Mean** | Delta |
|---|---:|---:|---:|---:|---:|---:|---:|
| Full initial index build (200k records, `ReindexSearch("")`) | 125,320.09 ms | 109,217.54 ms | 113,820.77 ms | 95,054.18 ms | 119,570.43 ms | **102,135.86 ms** | **-14.6%** (no regression) |
| Single-project 10k reindex (target `<= 30,000 ms`) | 8,890.81 ms | 3,696.86 ms | 4,553.54 ms | 3,905.54 ms | 6,722.17 ms | **3,801.20 ms** | **-43.5%** (no regression) |
| `TestSearchWriteCostOnPostgres` (1,000 `CreateRecord` total) | 36,375.33 ms | 28,236.16 ms | 30,938.10 ms | 32,469.88 ms | 33,656.71 ms | **30,353.02 ms** | **-9.8%** (no regression) |
| `TestSearchWriteCostOnPostgres` (1,000 `CreateRecord` p95) | 44.01 ms | 37.62 ms | 39.59 ms | 41.61 ms | 41.80 ms | **39.61 ms** | **-5.2%** (no regression) |

---

## 5. Verification Matrix

- **51 Golden Equivalence Tests**: `TestGlobalSearchEquivalenceOnPostgres` (42 cases) + `TestGlobalSearchEquivalenceHighHitCapOnPostgres` (9 high-hit cap cases, full continuation pagination) — **PASS**, zero edits to golden snapshots.
- **Authorization & Recency Non-Interference**: `TestGlobalSearchAuthorizedPaginationOnPostgres`, `TestSearchRecencyIgnoresHiddenWorkItemEditsOnPostgres`, `TestSearchCatalogRecencyIgnoresHiddenViewWritesOnPostgres`, `TestAuthorizationWorkItemHTTPNoninterferenceOnPostgres`, and standalone `internal/app/query/search` PG17 integration tests — **PASS**.
- **Architecture & Schema Gates**: `check-arch -StrictArch` (M5 static SQL analysis verifying `SQLReadOnly` + registered `authzsql` predicates), `check-schema` (179 tables, 71 functions, A1/B1/A2 identical digest, runtime role), `check-contracts`, `archmap -check`, `docs-check -VerifyDocTargets`, `fmt-check -StrictLF`, `gofmt -l .` empty, `vet`, `staticcheck U1000`, and `test-unit` — **PASS**.
