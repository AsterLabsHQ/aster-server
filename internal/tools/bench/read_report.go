package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FormatReadBenchMarkdown renders a ReadBenchReport into a clean GitHub-flavored Markdown report,
// including execution plans for slow scenarios and hierarchy child queries.
func FormatReadBenchMarkdown(r ReadBenchReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# 读取基准报告（%s 档）\n\n", r.Scale)
	fmt.Fprintf(&sb, "- 生成时间：`%s`\n", r.GeneratedAt.Format("2006-01-02 15:04:05 MST"))
	fmt.Fprintf(&sb, "- Git 提交：`%s`\n", r.GitCommit)
	fmt.Fprintf(&sb, "- 租户 `%s`，组织 Host `%s`\n", r.TenantID, r.OrganizationHost)
	fmt.Fprintf(&sb, "- 数据规模：`%s`（`seed=%d`，总耗时 `%.2fs`）\n", r.Scale, r.Seed, r.DurationSeconds)
	fmt.Fprintf(&sb, "- 数据库大小：`%s`\n\n", r.Machine.DatabaseSizeHuman)

	sb.WriteString("## 机器与数据库环境\n\n")
	sb.WriteString("| 项 | 值 |\n|---|---|\n")
	fmt.Fprintf(&sb, "| OS / Arch | `%s/%s` |\n", r.Machine.OS, r.Machine.Arch)
	fmt.Fprintf(&sb, "| CPU 核心数 | `%d` |\n", r.Machine.NumCPU)
	fmt.Fprintf(&sb, "| Go 版本 | `%s` |\n", r.Machine.GoVersion)
	fmt.Fprintf(&sb, "| PostgreSQL | `%s` |\n", r.Machine.PostgresVersion)
	fmt.Fprintf(&sb, "| PostgreSQL jit | `%s` |\n", r.Machine.JIT)
	fmt.Fprintf(&sb, "| shared_buffers / work_mem / effective_cache_size / max_connections | `%s` / `%s` / `%s` / `%s` |\n\n",
		r.Machine.SharedBuffers, r.Machine.WorkMem, r.Machine.EffectiveCache, r.Machine.MaxConnections)

	sb.WriteString("## 本租户数据量摘要\n\n")
	sb.WriteString("| 表 | 行数 |\n|---|---:|\n")
	for _, tbl := range []string{"tenant_members", "spaces", "projects", "records", "tasks", "task_dependencies", "record_links", "record_hierarchy_links", "record_plan_revisions", "record_comments", "audit_events", "member_notifications", "metric_charts", "automation_rules"} {
		if n, ok := r.RowCounts[tbl]; ok {
			fmt.Fprintf(&sb, "| `%s` | %d |\n", tbl, n)
		}
	}
	sb.WriteString("\n")

	sb.WriteString("## 读取场景汇总（Store 层 & HTTP 对照）\n\n")
	sb.WriteString("| 场景 | 通道 | 身份 | 迭代数 | p50 (ms) | p95 (ms) | p99 (ms) | 平均行数 | 目标 p95 (ms) | 结果 |\n")
	sb.WriteString("|---|---|---|---:|---:|---:|---:|---:|---:|---|\n")
	for _, sc := range r.Scenarios {
		for _, id := range sc.Identities {
			if !id.Applicable {
				fmt.Fprintf(&sb, "| %s (`%s`) | %s | `%s` | - | - | - | - | - | %.0f | N/A（%s） |\n",
					sc.Label, sc.Name, sc.Transport, id.Identity, sc.TargetP95Ms, id.Note)
				continue
			}
			status := "PASS"
			if id.Errors > 0 {
				status = fmt.Sprintf("ERROR (%d: %s)", id.Errors, id.LastError)
			} else if !id.Passed {
				status = fmt.Sprintf("**OVER** (%.1fx)", id.P95Ms/sc.TargetP95Ms)
			}
			fmt.Fprintf(&sb, "| %s (`%s`) | %s | `%s` | %d | %.2f | %.2f | %.2f | %.1f | %.0f | %s |\n",
				sc.Label, sc.Name, sc.Transport, id.Identity, id.Iterations, id.P50Ms, id.P95Ms, id.P99Ms, id.AvgRows, sc.TargetP95Ms, status)
		}
	}
	sb.WriteString("\n")

	if r.Comparison != nil && len(r.Comparison.Rows) > 0 {
		sb.WriteString("## 与基线报告对比\n\n")
		fmt.Fprintf(&sb, "- 基线提交：`%s`（规模 `%s`，生成时间 `%s`）\n",
			r.Comparison.BaselineCommit, r.Comparison.BaselineScale, r.Comparison.BaselineGeneratedAt.Format("2006-01-02 15:04:05 MST"))
		fmt.Fprintf(&sb, "- 变化汇总：改善 `%d` 项 / 稳定 `%d` 项 / 退化 `%d` 项（退化判定：p95 增幅 ≥ 20%% 且增加 > 5 ms，或由 PASS 变为 OVER）\n\n",
			r.Comparison.ImprovedCount, r.Comparison.StableCount, r.Comparison.RegressedCount)
		sb.WriteString("| 场景 | 通道 | 身份 | 基线 p95 (ms) | 当前 p95 (ms) | 差值 (ms) | 变化 (%) | 判定 |\n")
		sb.WriteString("|---|---|---|---:|---:|---:|---:|---|\n")
		for _, row := range r.Comparison.Rows {
			status := row.Status
			if status == "REGRESSED" {
				status = "**REGRESSED**"
			}
			fmt.Fprintf(&sb, "| %s (`%s`) | %s | `%s` | %.2f | %.2f | %+.2f | %+.1f%% | %s |\n",
				row.Label, row.Scenario, row.Transport, row.Identity,
				row.BaselineP95Ms, row.CurrentP95Ms, row.DeltaMs, row.DeltaPercent, status)
		}
		sb.WriteString("\n")
	}

	// Append EXPLAIN (ANALYZE, BUFFERS) sections for any over-target scenarios.
	hasSlow := false
	for _, sc := range r.Scenarios {
		for _, id := range sc.Identities {
			if len(id.SlowExplains) == 0 {
				continue
			}
			if !hasSlow {
				sb.WriteString("## 超标场景执行计划（EXPLAIN ANALYZE, BUFFERS）\n\n")
				hasSlow = true
			}
			fmt.Fprintf(&sb, "### `%s` — `%s`（p95 = `%.2f ms` > 目标 `%.0f ms`）\n\n",
				sc.Name, id.Identity, id.P95Ms, sc.TargetP95Ms)
			for idx, ex := range id.SlowExplains {
				fmt.Fprintf(&sb, "**最慢 SQL #%d**（采样耗时 `%.2f ms`）：\n\n```sql\n%s\n```\n\n```text\n%s\n```\n\n",
					idx+1, ex.QueryDurationMs, ex.SQLPreview, ex.Plan)
			}
		}
	}
	showHierarchyPlans := true
	for _, sc := range r.Scenarios {
		for _, id := range sc.Identities {
			for _, ex := range id.HierarchyExplains {
				if showHierarchyPlans {
					sb.WriteString("## 层级子项执行计划（EXPLAIN ANALYZE, BUFFERS）\n\n")
					showHierarchyPlans = false
				}
				fmt.Fprintf(&sb, "### `%s` · `%s`\n\nSQL 采样耗时 `%.2f ms`\n\n```sql\n%s\n```\n\n```text\n%s\n```\n\n",
					sc.Name, id.Identity, ex.QueryDurationMs, ex.SQLPreview, ex.Plan)
			}
		}
	}
	return sb.String()
}

// WriteReadBenchReport writes both `<basePath>.md` and `<basePath>.json`.
func WriteReadBenchReport(basePath string, report ReadBenchReport) (mdPath, jsonPath string, err error) {
	basePath = strings.TrimSuffix(basePath, ".md")
	basePath = strings.TrimSuffix(basePath, ".json")
	if err := os.MkdirAll(filepath.Dir(basePath), 0o755); err != nil {
		return "", "", fmt.Errorf("create report directory: %w", err)
	}
	mdPath = basePath + ".md"
	jsonPath = basePath + ".json"

	if err := os.WriteFile(mdPath, []byte(FormatReadBenchMarkdown(report)), 0o644); err != nil {
		return "", "", fmt.Errorf("write markdown report: %w", err)
	}
	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", "", fmt.Errorf("marshal json report: %w", err)
	}
	if err := os.WriteFile(jsonPath, rawJSON, 0o644); err != nil {
		return "", "", fmt.Errorf("write json report: %w", err)
	}
	return mdPath, jsonPath, nil
}
