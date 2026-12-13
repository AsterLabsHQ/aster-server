package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

type (
	PreviewCollaborators = automationtx.PreviewCollaborators
	AutomationRun        = automationmodel.AutomationRun
)

const (
	previewDeadlineEvent      = "work_item.date_reached"
	previewDwellEvent         = "work_item.dwell_elapsed"
	previewRecurringEvent     = "automation.recurring_scheduled"
	previewCollectionEvent    = "automation.collection_scheduled"
	previewChannelUnavailable = "automation_notification_channel_unavailable"
)

const previewScheduleLastDateSQL = `(SELECT max(previous.occurrence_date) FROM automation_runs previous
	WHERE (previous.tenant_id,previous.project_id,previous.rule_id,previous.schedule_generation)=
	(r.tenant_id,r.project_id,r.rule_id,r.schedule_generation))`

func previewDomainCode(err error) string {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status >= 400 && domain.Status < 500 {
		return domain.Code
	}
	return ""
}

func projectionPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func (s *Service) PreviewAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, input automationbiz.AutomationPreviewInput) (automationbiz.AutomationPreview, error) {
	if input.EventID != "" && input.RecordID != "" {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "请填写一个事件或工作项标识用于预览")
	}
	if input.EventID != "" && !automationmodel.ValidIdentifier(input.EventID) {
		return automationbiz.AutomationPreview{}, invalid("invalid_event_id", "请提供有效的触发事件标识")
	}
	if input.RecordID != "" && !platformid.IsValidUUIDv7(input.RecordID) {
		return automationbiz.AutomationPreview{}, invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if input.NodeID != "" && !automationmodel.ValidIdentifier(input.NodeID) {
		return automationbiz.AutomationPreview{}, invalid("invalid_node_id", "请提供有效的节点标识")
	}
	if input.NodeID != "" && input.RecordID == "" {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "节点试算需要工作项标识")
	}
	if input.ExpectedRevision != nil && *input.ExpectedRevision < 1 {
		return automationbiz.AutomationPreview{}, invalid("invalid_revision", "请提供正整数规则修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	defer tx.Rollback()
	configRevision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	if input.ExpectedRevision != nil && *input.ExpectedRevision != rule.Revision {
		return automationbiz.AutomationPreview{}, conflict("stale_revision", "自动化规则已修改，请刷新后重试")
	}
	if rule.Trigger.EventType == previewRecurringEvent {
		if input.EventID != "" || input.RecordID != "" {
			return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "度量摘要预览无需选择事件或工作项")
		}
		result, err := s.previewMetricDigestAutomation(ctx, tx, rule)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		return result, tx.Commit()
	}
	if input.EventID == "" && input.RecordID == "" {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "请填写一个事件或工作项标识用于预览")
	}
	if rule.Trigger.EventType == previewCollectionEvent {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "定时集合规则使用集合试算入口")
	}
	deadline := rule.Trigger.EventType == previewDeadlineEvent
	dwell := rule.Trigger.EventType == previewDwellEvent
	recordTrigger := deadline || dwell
	nodeDeadline := isAutomationNodeDeadline(rule.Trigger)
	nodeDwell := isAutomationNodeDwell(rule.Trigger)
	if recordTrigger != (input.RecordID != "") {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "定时规则使用工作项标识，事件规则使用事件标识")
	}
	if input.NodeID != "" && !nodeDeadline && !nodeDwell {
		return automationbiz.AutomationPreview{}, invalid("invalid_automation_preview_selector", "仅节点定时规则支持指定节点")
	}
	ctx, origin, err := s.loadAutomationRuleExecution(ctx, tx, rule, false)
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	var event eventmodel.SubscriptionEvent
	sourceID := input.RecordID
	if !recordTrigger {
		event, err = loadAutomationPreviewEvent(ctx, tx, rule, input.EventID)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		sourceID = event.Resource.ID
	}
	source, err := s.automationSourceRecord(ctx, tx, origin, rule, sourceID)
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	result := automationbiz.AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, EventID: event.ID,
		SourceRecordID: source.ID, ActionKind: rule.Action.Kind, Status: "skipped"}
	if source.TypeID != rule.Trigger.TypeID ||
		((nodeDeadline || dwell) && rule.Trigger.WorkflowID != "" && source.WorkflowID != rule.Trigger.WorkflowID) ||
		(dwell && !nodeDwell && source.Status != rule.Trigger.StatusID) ||
		(!recordTrigger && !automationmodel.TriggerMatchesEvent(rule.Trigger, event)) {
		result.ReasonCode = "trigger_mismatch"
		return result, tx.Commit()
	}
	if deadline {
		schedule, err := s.previewAutomationDeadline(ctx, tx, rule, source, input.NodeID, clock.System().Now())
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		if schedule.ReasonCode != "" {
			result.ReasonCode = schedule.ReasonCode
			if schedule.Failed {
				result.Status = "failed"
			}
			return result, tx.Commit()
		}
		result.ScheduledFor, result.SourceNodeID, result.SourceNodeAttempt = schedule.ScheduledFor, schedule.NodeID, schedule.NodeAttempt
		result.OccurrenceDate, result.DatePhase = schedule.OccurrenceDate, schedule.DatePhase
		if result.ScheduledFor == nil {
			result.ReasonCode = "deadline_not_set"
			return result, tx.Commit()
		}
	}
	if dwell {
		schedule, err := automationDwellPreview(ctx, tx, rule, source.ID, input.NodeID)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		if schedule == nil {
			result.ReasonCode = "dwell_not_applicable"
			return result, tx.Commit()
		}
		result.ScheduledFor, result.SourceEnteredAt = &schedule.scheduledFor, &schedule.enteredAt
		result.SourceNodeID, result.SourceNodeAttempt = schedule.nodeID, schedule.nodeAttempt()
		result.SourceStatusID = schedule.statusID
		if rule.Enabled && schedule.scheduledFor.Before(rule.UpdatedAt) {
			result.ReasonCode = "dwell_elapsed_before_activation"
			return result, tx.Commit()
		}
	}
	notificationOrigin := (automationRunTrigger{
		event: event, scheduledFor: result.ScheduledFor,
		nodeID: result.SourceNodeID, nodeAttempt: result.SourceNodeAttempt,
	}).notificationNodeOrigin(rule, source)
	if !recordTrigger {
		result.SourceNodeID, result.SourceNodeAttempt = notificationOrigin.NodeID, notificationOrigin.Attempt
	}
	skipReason, err := s.evaluateAutomationRule(ctx, tx, rule, configRevision, source, event.Resource.Revision)
	if err == nil && skipReason != "" {
		result.ReasonCode = skipReason
		return result, tx.Commit()
	}
	if err == nil {
		_, result.RecipientResolution, err = s.applyAutomationRecordAction(ctx, tx, origin, rule, configRevision, source, "", notificationOrigin, true)
	}
	if err != nil {
		result.ReasonCode = previewDomainCode(err)
		if result.ReasonCode == "" {
			return automationbiz.AutomationPreview{}, err
		}
		if !automationActionSkipped(result.ReasonCode) {
			result.Status = "failed"
		}
	} else {
		result.Status = "would_apply"
	}
	return result, tx.Commit()
}

func loadAutomationPreviewEvent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, eventID string) (eventmodel.SubscriptionEvent, error) {
	var eventType string
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT o.event_type, (`+outbox.CustomerOutboxPayloadSQL+`) FROM event_outbox o
		JOIN audit_events audit ON audit.id = o.event_id
		WHERE (o.tenant_id, o.project_id, o.event_id) = ($1,$2,$3) AND o.customer_visible
			AND `+automationEventOriginSQL,
		rule.TenantID, rule.ProjectID, eventID).Scan(&eventType, &payload)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(payload) == 0) {
		return eventmodel.SubscriptionEvent{}, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	if err != nil {
		return eventmodel.SubscriptionEvent{}, err
	}
	event, err := eventmodel.ProjectScopedSubscriptionEvent(payload, rule.TenantID, rule.ProjectID, eventID, eventType)
	if err != nil || event.Resource.Type != "work_item" {
		return eventmodel.SubscriptionEvent{}, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	return event, nil
}

func (s *Service) ListAutomationRuns(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, input automationmodel.RecordPageQuery) (automationbiz.AutomationRunPage, error) {
	limit, err := projectionPageLimit(input.Limit)
	if err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	if input.Cursor != "" && !automationmodel.ValidIdentifier(input.Cursor) {
		return automationbiz.AutomationRunPage{}, invalid("invalid_cursor", "自动化记录分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	defer tx.Rollback()
	if _, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	if err := requireAutomationRuleHistory(ctx, tx, actor.TenantID, projectID, ruleID); err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	var before *int64
	if input.Cursor != "" {
		var position int64
		err := tx.QueryRowContext(ctx, `SELECT trigger_position FROM automation_runs
			WHERE (tenant_id, project_id, rule_id, id) = ($1,$2,$3,$4)`, actor.TenantID, projectID, ruleID, input.Cursor).Scan(&position)
		if errors.Is(err, sql.ErrNoRows) {
			return automationbiz.AutomationRunPage{}, invalid("invalid_cursor", "自动化记录分页标识无效")
		}
		if err != nil {
			return automationbiz.AutomationRunPage{}, err
		}
		before = &position
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, origin_kind, rule_id, rule_revision, COALESCE(trigger_event_id, ''),
		COALESCE(source_record_id::text,''), COALESCE(result_record_id::text,''), status, COALESCE(reason_code,''), processed_at, scheduled_for,
		COALESCE(source_node_id,''), COALESCE(source_node_attempt,0), COALESCE(source_status_id,''), source_entered_at,
		COALESCE(to_char(occurrence_date, 'YYYY-MM-DD'), ''), COALESCE(date_phase, ''), COALESCE(collection_batch_id::text, '')
		FROM automation_runs
		WHERE (tenant_id, project_id, rule_id) = ($1,$2,$3)
		AND ($4::bigint IS NULL OR (trigger_position,id) < ($4,$5)) ORDER BY trigger_position DESC,id DESC LIMIT $6`,
		actor.TenantID, projectID, ruleID, before, input.Cursor, limit+1)
	if err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	items, err := platformdb.ScanRows(rows, scanAutomationRun)
	if err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	page := automationbiz.AutomationRunPage{Items: items}
	if len(items) > limit {
		page.Items, page.NextCursor = items[:limit], items[limit-1].ID
	}
	if err := s.collaborators.Preview.LoadChannelReceipts(ctx, tx, actor.TenantID, projectID, page.Items); err != nil {
		return automationbiz.AutomationRunPage{}, err
	}
	return page, tx.Commit()
}

func scanAutomationRun(row scanner) (AutomationRun, error) {
	var result AutomationRun
	var scheduledFor, enteredAt sql.NullTime
	err := row.Scan(&result.ID, &result.OriginKind, &result.RuleID, &result.RuleRevision, &result.EventID,
		&result.SourceRecordID, &result.ResultRecordID, &result.Status, &result.ReasonCode, &result.ProcessedAt, &scheduledFor,
		&result.SourceNodeID, &result.SourceNodeAttempt, &result.SourceStatusID, &enteredAt, &result.OccurrenceDate, &result.DatePhase,
		&result.CollectionBatchID)
	result.ProcessedAt = result.ProcessedAt.UTC()
	if scheduledFor.Valid {
		value := scheduledFor.Time.UTC()
		result.ScheduledFor = &value
	}
	if enteredAt.Valid {
		value := enteredAt.Time.UTC()
		result.SourceEnteredAt = &value
	}
	return result, err
}

func previewActiveDigestMemberCount(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members []string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members member
		JOIN tenant_members roster ON (roster.tenant_id,roster.id)=(member.tenant_id,member.member_id)
		LEFT JOIN users account ON account.id=roster.user_id
		WHERE (member.tenant_id,member.project_id)=($1,$2) AND member.member_id=ANY($3::text[])
		AND roster.disabled_at IS NULL AND (roster.user_id IS NULL OR account.status='active')`, tenantID, projectID, members).Scan(&count)
	return count, err
}

func (s *Service) previewMetricDigestAutomation(ctx context.Context, tx *sql.Tx, rule automationRuleRevision) (automationbiz.AutomationPreview, error) {
	result := automationbiz.AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, ActionKind: rule.Action.Kind, Status: "skipped"}
	if !rule.Enabled {
		result.ReasonCode = "automation_rule_paused"
		return result, nil
	}
	if err := s.collaborators.Preview.CheckGrant(ctx, tx, rule); err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	var when time.Time
	err := tx.QueryRowContext(ctx, `SELECT to_char(slot.local_date,'YYYY-MM-DD'),slot.scheduled_for
		FROM automation_rule_revisions r
		JOIN LATERAL automation_collection_occurrence(r.trigger->'schedule',r.schedule_active_since,
			statement_timestamp(),`+previewScheduleLastDateSQL+`,true) slot ON true
		WHERE (r.tenant_id,r.project_id,r.rule_id,r.revision)=($1,$2,$3,$4)`, rule.TenantID, rule.ProjectID,
		rule.ID, rule.Revision).Scan(&result.OccurrenceDate, &when)
	if errors.Is(err, sql.ErrNoRows) {
		result.ReasonCode = "automation_schedule_finished"
		return result, nil
	}
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	when = when.UTC()
	result.ScheduledFor = &when
	if rule.Action.ChannelID != "" {
		if err := s.collaborators.Preview.CheckChannel(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.ChannelID); err != nil {
			if previewDomainCode(err) != previewChannelUnavailable {
				return automationbiz.AutomationPreview{}, err
			}
			result.Status, result.ReasonCode = "failed", previewChannelUnavailable
			return result, nil
		}
	} else {
		count, err := previewActiveDigestMemberCount(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.MemberIDs)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		if count == 0 {
			result.ReasonCode = "metric_digest_recipients_unavailable"
			return result, nil
		}
	}
	result.Status = "would_apply"
	return result, nil
}
