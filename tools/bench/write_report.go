package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FormatWriteBenchMarkdown renders a WriteBenchReport into GitHub-flavored Markdown.
func FormatWriteBenchMarkdown(r WriteBenchReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# 并发写入压测报告（%s 档）\n\n", r.Scale)
	fmt.Fprintf(&sb, "- 生成时间：`%s`\n", r.GeneratedAt.Format("2006-01-02 15:04:05 MST"))
	fmt.Fprintf(&sb, "- Git 提交：`%s`\n", r.GitCommit)
	fmt.Fprintf(&sb, "- 租户 `%s`（`%s`），PostgreSQL jit `%s`\n", r.TenantID, r.TenantSlug, r.Machine.JIT)
	fmt.Fprintf(&sb, "- 数据规模：`%s`（`seed=%d`，总耗时 `%.2fs`）\n", r.Scale, r.Seed, r.DurationSeconds)
	fmt.Fprintf(&sb, "- 数据库大小：`%s`（PostgreSQL `max_connections=%s`，压测连接池上限 `48`）\n\n", r.Machine.DatabaseSizeHuman, r.Machine.MaxConnections)

	sb.WriteString("## 场景汇总\n\n")
	sb.WriteString("| 场景 | 并发写入者 | 项目数 | 成功写入 | 吞吐 (ops/s) | p50 (ms) | p95 (ms) | p99 (ms) | 预期冲突 (409) | 死锁 | 意外错误 | 对账 | 结论 |\n")
	sb.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|---|\n")
	for _, sc := range r.Scenarios {
		reconStr := "PASS"
		if !sc.Reconciliation.Reconciled {
			reconStr = "FAIL"
		}
		verdict := "PASS"
		if !sc.Passed {
			verdict = "**FAIL**"
		}
		fmt.Fprintf(&sb, "| %s (`%s`) | %d | %d | %d | %.1f | %.2f | %.2f | %.2f | %d | %d | %d | %s | %s |\n",
			sc.Label, sc.Name, sc.Writers, sc.ProjectCount, sc.TotalSucceeded, sc.ThroughputOpsPerS,
			sc.OverallP50Ms, sc.OverallP95Ms, sc.OverallP99Ms,
			sc.ExpectedConflicts, sc.Deadlocks, sc.UnexpectedErrors, reconStr, verdict)
	}
	sb.WriteString("\n")

	for _, sc := range r.Scenarios {
		fmt.Fprintf(&sb, "## 场景明细：`%s`（%s）\n\n", sc.Name, sc.Label)

		sb.WriteString("### 按操作类型延迟分布\n\n")
		sb.WriteString("| 操作 | 成功数 | 预期冲突 (409) | 死锁 | 意外错误 | p50 (ms) | p95 (ms) | p99 (ms) | Max (ms) |\n")
		sb.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, op := range sc.Operations {
			fmt.Fprintf(&sb, "| `%s` | %d | %d | %d | %d | %.2f | %.2f | %.2f | %.2f |\n",
				op.Operation, op.Succeeded, op.ExpectedConflicts, op.Deadlocks, op.UnexpectedErrors,
				op.P50Ms, op.P95Ms, op.P99Ms, op.MaxMs)
		}
		sb.WriteString("\n")

		sb.WriteString("### 发件箱、通知与审计对账\n\n")
		rec := sc.Reconciliation
		sb.WriteString("| 对账项 | 数值 |\n|---|---:|\n")
		fmt.Fprintf(&sb, "| 成功提交写入数 | %d |\n", rec.CommittedWrites)
		fmt.Fprintf(&sb, "| `audit_events` 新增数 | %d |\n", rec.AuditEventsDelta)
		fmt.Fprintf(&sb, "| `event_outbox` 新增数 | %d |\n", rec.OutboxEventsDelta)
		fmt.Fprintf(&sb, "| 评论 @提及通知 预期 / 实增 | %d / %d |\n", rec.MentionNotificationsExpected, rec.MentionNotificationsDelta)
		fmt.Fprintf(&sb, "| 自动化执行新增数 / 自动化通知新增数 | %d / %d |\n", rec.AutomationRunsDelta, rec.AutomationNotificationsDelta)
		fmt.Fprintf(&sb, "| 压测后积压：自动化发件箱 / 渠道投递 / Webhook 投递 / 节点提交 | %d / %d / %d / %d |\n",
			rec.PendingAutomationOutbox, rec.PendingChannelDeliveries, rec.PendingWebhookDeliveries, rec.PendingNodeIntents)
		fmt.Fprintf(&sb, "| 后台队列排空耗时 | %.2fs |\n", rec.DrainDurationSeconds)
		fmt.Fprintf(&sb, "| 对账结果 | `%v` |\n\n", rec.Reconciled)
		if len(rec.Notes) > 0 {
			for _, n := range rec.Notes {
				fmt.Fprintf(&sb, "- 对账异常：%s\n", n)
			}
			sb.WriteString("\n")
		}

		fmt.Fprintf(&sb, "### 全库锁等待采样（`pg_locks` 采样 %d 次，间隔 100ms）\n\n", sc.LockSampleTicks)
		sb.WriteString("本节覆盖当前数据库内所有租户的会话。\n\n")
		if len(sc.TopLockWaits) == 0 {
			sb.WriteString("压测期间未采样到显著锁等待。\n\n")
		} else {
			sb.WriteString("| 采样次数 | 锁类型 | 模式 | 关联对象 | WaitEvent | SQL 片段 |\n")
			sb.WriteString("|---:|---|---|---|---|---|\n")
			for _, lw := range sc.TopLockWaits {
				q := strings.ReplaceAll(lw.QuerySample, "|", "\\|")
				fmt.Fprintf(&sb, "| %d | `%s` | `%s` | `%s` | `%s` | `%s` |\n",
					lw.SampleCount, lw.LockType, lw.Mode, lw.Relation, lw.WaitEvent, q)
			}
			sb.WriteString("\n")
		}

		if len(sc.SampleErrors) > 0 {
			sb.WriteString("### 错误样例\n\n")
			for _, e := range sc.SampleErrors {
				fmt.Fprintf(&sb, "- `%s`\n", e)
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// WriteWriteBenchReport writes `<basePath>.md` and `<basePath>.json`.
func WriteWriteBenchReport(basePath string, report WriteBenchReport) (mdPath, jsonPath string, err error) {
	basePath = strings.TrimSuffix(basePath, ".md")
	basePath = strings.TrimSuffix(basePath, ".json")
	if err := os.MkdirAll(filepath.Dir(basePath), 0o755); err != nil {
		return "", "", fmt.Errorf("create report directory: %w", err)
	}
	mdPath = basePath + ".md"
	jsonPath = basePath + ".json"

	if err := os.WriteFile(mdPath, []byte(FormatWriteBenchMarkdown(report)), 0o644); err != nil {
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
