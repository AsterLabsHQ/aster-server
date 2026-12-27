package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"time"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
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
	var eventRevision int64
	sourceID := input.RecordID
	if !recordTrigger {
		event, eventRevision, err = loadAutomationEvent(ctx, tx, rule, input.EventID)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		sourceID = event.Resource.ID
	}
	source, err := s.automationSourceRecord(ctx, tx, origin, rule, sourceID)
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	actions := rule.Actions
	result := automationbiz.AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, EventID: event.ID,
		SourceRecordID: source.ID, ActionKind: actions[0].Kind, Status: "skipped"}
	fillPreviewSteps := func(status, reason string) []automationmodel.AutomationPreviewStep {
		steps := make([]automationmodel.AutomationPreviewStep, len(actions))
		for i, action := range actions {
			steps[i] = automationmodel.AutomationPreviewStep{Kind: action.Kind, Status: status, ReasonCode: reason}
		}
		return steps
	}
	if source.TypeID != rule.Trigger.TypeID ||
		((nodeDeadline || dwell) && rule.Trigger.WorkflowID != "" && source.WorkflowID != rule.Trigger.WorkflowID) ||
		(dwell && !nodeDwell && source.Status != rule.Trigger.StatusID) ||
		(!recordTrigger && !automationmodel.TriggerMatchesEvent(rule.Trigger, event)) {
		result.ReasonCode = "trigger_mismatch"
		result.Steps = fillPreviewSteps("skipped", result.ReasonCode)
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
			result.Steps = fillPreviewSteps(result.Status, result.ReasonCode)
			return result, tx.Commit()
		}
		result.ScheduledFor, result.SourceNodeID, result.SourceNodeAttempt = schedule.ScheduledFor, schedule.NodeID, schedule.NodeAttempt
		result.OccurrenceDate, result.DatePhase = schedule.OccurrenceDate, schedule.DatePhase
		if result.ScheduledFor == nil {
			result.ReasonCode = "deadline_not_set"
			result.Steps = fillPreviewSteps("skipped", result.ReasonCode)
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
			result.Steps = fillPreviewSteps("skipped", result.ReasonCode)
			return result, tx.Commit()
		}
		result.ScheduledFor, result.SourceEnteredAt = &schedule.scheduledFor, &schedule.enteredAt
		result.SourceNodeID, result.SourceNodeAttempt = schedule.nodeID, schedule.nodeAttempt()
		result.SourceStatusID = schedule.statusID
		if rule.Enabled && schedule.scheduledFor.Before(rule.UpdatedAt) {
			result.ReasonCode = "dwell_elapsed_before_activation"
			result.Steps = fillPreviewSteps("skipped", result.ReasonCode)
			return result, tx.Commit()
		}
	}
	previewTrigger := automationRunTrigger{
		event: event, scheduledFor: result.ScheduledFor,
		nodeID: result.SourceNodeID, nodeAttempt: result.SourceNodeAttempt,
	}
	if !recordTrigger {
		for _, action := range actions {
			if action.Kind == automationSendNotification {
				notificationOrigin := previewTrigger.notificationNodeOriginFor(rule, action, source)
				result.SourceNodeID, result.SourceNodeAttempt = notificationOrigin.NodeID, notificationOrigin.Attempt
				break
			}
		}
	}
	skipReason, err := s.evaluateAutomationRule(ctx, tx, rule, configRevision, source, eventRevision)
	if err != nil {
		result.ReasonCode = previewDomainCode(err)
		if result.ReasonCode == "" {
			return automationbiz.AutomationPreview{}, err
		}
		result.Status = "failed"
		result.Steps = fillPreviewSteps("failed", result.ReasonCode)
		return result, tx.Commit()
	}
	if skipReason != "" {
		result.ReasonCode = skipReason
		result.Steps = fillPreviewSteps("skipped", result.ReasonCode)
		return result, tx.Commit()
	}
	if err := s.previewAutomationSteps(ctx, tx, origin, rule, configRevision, source, previewTrigger, &result); err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	return result, tx.Commit()
}

func (s *Service) previewAutomationSteps(ctx context.Context, tx *sql.Tx, origin actor, rule automationRuleRevision,
	configRevision int64, source automationWorkItem, trigger automationRunTrigger, result *automationbiz.AutomationPreview,
) error {
	actions := rule.Actions
	result.Steps = make([]automationmodel.AutomationPreviewStep, len(actions))
	overlay := &automationtx.PreviewSourceOverlay{Values: map[string]json.RawMessage{}}
	outcome := automationbiz.NewRunOutcome(actions, true)
	for i, action := range actions {
		if outcome.Status == "failed" {
			result.Steps[i] = automationmodel.AutomationPreviewStep{Kind: action.Kind, Status: "skipped"}
			continue
		}
		stepOrigin := trigger.notificationNodeOriginFor(rule, action, source)
		applied, err := s.applyAutomationStepAction(ctx, tx, origin, rule, configRevision, source, "", i, stepOrigin, overlay, true)
		code := previewDomainCode(err)
		if err != nil && code == "" {
			return err
		}
		step := outcome.Record(i, "", code)
		result.Steps[i] = automationmodel.AutomationPreviewStep{
			Kind: step.Kind, Status: step.Status, ReasonCode: step.ReasonCode,
			RecipientResolution: applied.recipients, AssigneeResult: applied.assignees,
		}
		if step.Status != "would_apply" {
			continue
		}
		switch action.Kind {
		case "set_fields":
			maps.Copy(overlay.Values, action.Values)
		case automationTransitionStatus:
			overlay.Status = action.ToStatusID
		case automationmodel.AutomationSetAssignees:
			overlay.AssigneeIDs = applied.assignees.MemberIDs
		case automationSetDates:
			if action, err = resolveAutomationDates(ctx, tx, rule, action); err != nil {
				return err
			}
			if action.StartDate != nil {
				value := *action.StartDate
				overlay.StartDate = &value
			}
			if action.DueDate != nil {
				value := *action.DueDate
				overlay.DueDate = &value
			}
		}
	}
	result.Status, result.ReasonCode = outcome.Status, outcome.ReasonCode
	if len(result.Steps) > 0 {
		result.RecipientResolution = result.Steps[0].RecipientResolution
	}
	return nil
}

func loadAutomationEvent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, eventID string) (eventmodel.SubscriptionEvent, int64, error) {
	var eventType string
	var payload []byte
	var revision int64
	// Transition staleness is internal execution state. Its revision comes
	// only from the audit row paired with this work item and event.
	err := tx.QueryRowContext(ctx, `SELECT o.event_type, audit.resource_revision, `+authzsql.RecordAccess+`
		FROM event_outbox o JOIN audit_events audit ON audit.id=o.event_id
		WHERE (o.tenant_id, o.project_id, o.event_id) = ($1,$2,$3) AND `+automationSnapshotSQL,
		rule.TenantID, rule.ProjectID, eventID).Scan(&eventType, &revision, &payload)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(payload) == 0) {
		return eventmodel.SubscriptionEvent{}, 0, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	if err != nil {
		return eventmodel.SubscriptionEvent{}, 0, err
	}
	event, err := eventmodel.ReadDelivery(payload, rule.TenantID, rule.ProjectID, eventID, eventType)
	if err != nil || event.Resource.Type != "work_item" {
		return eventmodel.SubscriptionEvent{}, 0, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	return event, revision, nil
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
		COALESCE(to_char(occurrence_date, 'YYYY-MM-DD'), ''), COALESCE(date_phase, ''), COALESCE(collection_batch_id::text, ''), steps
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
	var rawSteps []byte
	err := row.Scan(&result.ID, &result.OriginKind, &result.RuleID, &result.RuleRevision, &result.EventID,
		&result.SourceRecordID, &result.ResultRecordID, &result.Status, &result.ReasonCode, &result.ProcessedAt, &scheduledFor,
		&result.SourceNodeID, &result.SourceNodeAttempt, &result.SourceStatusID, &enteredAt, &result.OccurrenceDate, &result.DatePhase,
		&result.CollectionBatchID, &rawSteps)
	if err != nil {
		return AutomationRun{}, err
	}
	if len(rawSteps) > 0 {
		if err := json.Unmarshal(rawSteps, &result.Steps); err != nil {
			return AutomationRun{}, err
		}
	}
	result.ProcessedAt = result.ProcessedAt.UTC()
	if scheduledFor.Valid {
		value := scheduledFor.Time.UTC()
		result.ScheduledFor = &value
	}
	if enteredAt.Valid {
		value := enteredAt.Time.UTC()
		result.SourceEnteredAt = &value
	}
	return result, nil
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
	action := rule.Actions[0]
	result := automationbiz.AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, ActionKind: action.Kind, Status: "skipped"}
	finish := func() automationbiz.AutomationPreview {
		result.Steps = []automationmodel.AutomationPreviewStep{{Kind: action.Kind, Status: result.Status, ReasonCode: result.ReasonCode}}
		return result
	}
	if !rule.Enabled {
		result.ReasonCode = "automation_rule_paused"
		return finish(), nil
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
		return finish(), nil
	}
	if err != nil {
		return automationbiz.AutomationPreview{}, err
	}
	when = when.UTC()
	result.ScheduledFor = &when
	if action.ChannelID != "" {
		if err := s.collaborators.Preview.CheckChannel(ctx, tx, rule.TenantID, rule.ProjectID, action.ChannelID); err != nil {
			if previewDomainCode(err) != previewChannelUnavailable {
				return automationbiz.AutomationPreview{}, err
			}
			result.Status, result.ReasonCode = "failed", previewChannelUnavailable
			return finish(), nil
		}
	} else {
		count, err := previewActiveDigestMemberCount(ctx, tx, rule.TenantID, rule.ProjectID, action.MemberIDs)
		if err != nil {
			return automationbiz.AutomationPreview{}, err
		}
		if count == 0 {
			result.ReasonCode = "metric_digest_recipients_unavailable"
			return finish(), nil
		}
	}
	result.Status = "would_apply"
	return finish(), nil
}
