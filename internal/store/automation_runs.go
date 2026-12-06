package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/eventkit"
)

type AutomationPreviewInput struct {
	EventID          string `json:"eventId,omitempty"`
	RecordID         string `json:"recordId,omitempty"`
	NodeID           string `json:"nodeId,omitempty"`
	ExpectedRevision *int64 `json:"expectedRevision,omitempty"`
}

type AutomationPreview struct {
	RuleID              string                                      `json:"ruleId"`
	RuleRevision        int64                                       `json:"ruleRevision"`
	EventID             string                                      `json:"eventId,omitempty"`
	ScheduledFor        *time.Time                                  `json:"scheduledFor,omitempty"`
	OccurrenceDate      string                                      `json:"occurrenceDate,omitempty"`
	DatePhase           string                                      `json:"datePhase,omitempty"`
	SourceRecordID      string                                      `json:"sourceRecordId,omitempty"`
	SourceNodeID        string                                      `json:"sourceNodeId,omitempty"`
	SourceNodeAttempt   int                                         `json:"sourceNodeAttempt,omitempty"`
	SourceStatusID      string                                      `json:"sourceStatusId,omitempty"`
	SourceEnteredAt     *time.Time                                  `json:"sourceEnteredAt,omitempty"`
	ActionKind          string                                      `json:"actionKind"`
	Status              string                                      `json:"status"`
	ReasonCode          string                                      `json:"reasonCode,omitempty"`
	RecipientResolution []AutomationNotificationRecipientResolution `json:"recipientResolution,omitempty"`
}

type AutomationRun struct {
	ID                string                              `json:"id"`
	OriginKind        string                              `json:"originKind"`
	RuleID            string                              `json:"ruleId"`
	RuleRevision      int64                               `json:"ruleRevision"`
	EventID           string                              `json:"eventId,omitempty"`
	ScheduledFor      *time.Time                          `json:"scheduledFor,omitempty"`
	OccurrenceDate    string                              `json:"occurrenceDate,omitempty"`
	DatePhase         string                              `json:"datePhase,omitempty"`
	CollectionBatchID string                              `json:"collectionBatchId,omitempty"`
	SourceRecordID    string                              `json:"sourceRecordId,omitempty"`
	SourceNodeID      string                              `json:"sourceNodeId,omitempty"`
	SourceNodeAttempt int                                 `json:"sourceNodeAttempt,omitempty"`
	SourceStatusID    string                              `json:"sourceStatusId,omitempty"`
	SourceEnteredAt   *time.Time                          `json:"sourceEnteredAt,omitempty"`
	ResultRecordID    string                              `json:"resultRecordId,omitempty"`
	Status            string                              `json:"status"`
	ReasonCode        string                              `json:"reasonCode,omitempty"`
	ProcessedAt       time.Time                           `json:"processedAt"`
	ChannelDelivery   *NotificationChannelDeliveryReceipt `json:"channelDelivery,omitempty"`
}

type AutomationRunPage struct {
	Items      []AutomationRun `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

func (s *Store) PreviewAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, input AutomationPreviewInput) (AutomationPreview, error) {
	if input.EventID != "" && input.RecordID != "" {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "请填写一个事件或工作项标识用于预览")
	}
	if input.EventID != "" && !configIdentifier.MatchString(input.EventID) {
		return AutomationPreview{}, invalid("invalid_event_id", "请提供有效的触发事件标识")
	}
	if input.RecordID != "" && !ValidWorkItemID(input.RecordID) {
		return AutomationPreview{}, invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if input.NodeID != "" && !configIdentifier.MatchString(input.NodeID) {
		return AutomationPreview{}, invalid("invalid_node_id", "请提供有效的节点标识")
	}
	if input.NodeID != "" && input.RecordID == "" {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "节点试算需要工作项标识")
	}
	if input.ExpectedRevision != nil && *input.ExpectedRevision < 1 {
		return AutomationPreview{}, invalid("invalid_revision", "请提供正整数规则修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return AutomationPreview{}, err
	}
	defer tx.Rollback()
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return AutomationPreview{}, err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return AutomationPreview{}, err
	}
	if input.ExpectedRevision != nil && *input.ExpectedRevision != rule.Revision {
		return AutomationPreview{}, conflict("stale_revision", "自动化规则已修改，请刷新后重试")
	}
	if rule.Trigger.EventType == automationRecurringScheduledEvent {
		if input.EventID != "" || input.RecordID != "" {
			return AutomationPreview{}, invalid("invalid_automation_preview_selector", "度量摘要预览无需选择事件或工作项")
		}
		result, err := previewMetricDigestAutomation(ctx, tx, rule)
		if err != nil {
			return AutomationPreview{}, err
		}
		return result, tx.Commit()
	}
	if input.EventID == "" && input.RecordID == "" {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "请填写一个事件或工作项标识用于预览")
	}
	if rule.Trigger.EventType == automationCollectionEventType {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "定时集合规则使用集合试算入口")
	}
	deadline := rule.Trigger.EventType == automationDeadlineEventType
	dwell := rule.Trigger.EventType == automationDwellEventType
	recordTrigger := deadline || dwell
	nodeDeadline := isAutomationNodeDeadline(rule.Trigger)
	nodeDwell := isAutomationNodeDwell(rule.Trigger)
	if recordTrigger != (input.RecordID != "") {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "定时规则使用工作项标识，事件规则使用事件标识")
	}
	if input.NodeID != "" && !nodeDeadline && !nodeDwell {
		return AutomationPreview{}, invalid("invalid_automation_preview_selector", "仅节点定时规则支持指定节点")
	}
	ctx, origin, err := loadAutomationRuleExecution(ctx, tx, rule, false)
	if err != nil {
		return AutomationPreview{}, err
	}
	var event eventkit.SubscriptionEvent
	sourceID := input.RecordID
	if !recordTrigger {
		event, err = loadAutomationPreviewEvent(ctx, tx, rule, input.EventID)
		if err != nil {
			return AutomationPreview{}, err
		}
		sourceID = event.Resource.ID
	}
	source, err := automationSourceRecord(ctx, tx, origin, rule, sourceID)
	if err != nil {
		return AutomationPreview{}, err
	}
	result := AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, EventID: event.ID,
		SourceRecordID: source.ID, ActionKind: rule.Action.Kind, Status: "skipped"}
	if source.TypeID != rule.Trigger.TypeID ||
		((nodeDeadline || dwell) && rule.Trigger.WorkflowID != "" && source.WorkflowID != rule.Trigger.WorkflowID) ||
		(dwell && !nodeDwell && source.Status != rule.Trigger.StatusID) ||
		(!recordTrigger && !automationTriggerMatches(rule.Trigger, event)) {
		result.ReasonCode = "trigger_mismatch"
		return result, tx.Commit()
	}
	if deadline {
		allowed, err := automationDeadlineSourceAllowed(ctx, tx, rule)
		if err != nil {
			return AutomationPreview{}, err
		}
		if allowed && rule.Trigger.Deadline.Recurrence != nil {
			stopped, err := automationRecurringDeadlineStopped(ctx, tx, rule, source)
			if err != nil {
				if result.ReasonCode = automationDomainCode(err); result.ReasonCode == "" {
					return AutomationPreview{}, err
				}
				result.Status = "failed"
				return result, tx.Commit()
			}
			if stopped {
				result.ReasonCode = "recurrence_stopped"
				return result, tx.Commit()
			}
			schedule, err := automationRecurringDeadlinePreview(ctx, tx, rule, source.ID, input.NodeID, time.Now())
			if err != nil {
				return AutomationPreview{}, err
			}
			if schedule.stopped {
				result.ReasonCode = "recurrence_stopped"
				return result, tx.Commit()
			}
			if schedule.instant.Valid {
				when := schedule.instant.Time.UTC()
				result.ScheduledFor, result.SourceNodeID, result.SourceNodeAttempt = &when, schedule.nodeID, schedule.attempt
				result.OccurrenceDate, result.DatePhase = schedule.date, schedule.phase
			}
		} else if allowed && nodeDeadline {
			schedule, err := automationNodeDeadlinePreview(ctx, tx, rule, source.ID, input.NodeID)
			if err != nil {
				return AutomationPreview{}, err
			}
			if schedule != nil {
				result.ScheduledFor, result.SourceNodeID, result.SourceNodeAttempt = &schedule.scheduledFor, schedule.nodeID, schedule.nodeAttempt
			}
		} else if allowed {
			result.ScheduledFor, err = automationDeadlinePreviewTime(ctx, tx, rule, source)
			if err != nil {
				return AutomationPreview{}, err
			}
		}
		if result.ScheduledFor == nil {
			result.ReasonCode = "deadline_not_set"
			return result, tx.Commit()
		}
	}
	if dwell {
		schedule, err := automationDwellPreview(ctx, tx, rule, source.ID, input.NodeID)
		if err != nil {
			return AutomationPreview{}, err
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
	notificationOrigin := (automationRunTrigger{event: event, scheduledFor: result.ScheduledFor,
		nodeID: result.SourceNodeID, nodeAttempt: result.SourceNodeAttempt}).notificationNodeOrigin(rule, source)
	if !recordTrigger {
		result.SourceNodeID, result.SourceNodeAttempt = notificationOrigin.nodeID, notificationOrigin.attempt
	}
	skipReason, err := evaluateAutomationRule(ctx, tx, rule, configRevision, source, event.Resource.Revision)
	if err == nil && skipReason != "" {
		result.ReasonCode = skipReason
		return result, tx.Commit()
	}
	if err == nil {
		_, err = applyAutomationRecordAction(ctx, tx, origin, rule, configRevision, source, "", notificationOrigin, true,
			&result.RecipientResolution)
	}
	if err != nil {
		result.ReasonCode = automationDomainCode(err)
		if result.ReasonCode == "" {
			return AutomationPreview{}, err
		}
		if !automationActionSkipped(result.ReasonCode) {
			result.Status = "failed"
		}
	} else {
		result.Status = "would_apply"
	}
	return result, tx.Commit()
}

func loadAutomationPreviewEvent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, eventID string) (eventkit.SubscriptionEvent, error) {
	var eventType string
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT o.event_type, (`+eventkit.CustomerOutboxPayloadSQL+`) FROM event_outbox o
		JOIN audit_events audit ON audit.id = o.event_id
		WHERE (o.tenant_id, o.project_id, o.event_id) = ($1,$2,$3) AND o.customer_visible
			AND `+automationEventOriginSQL,
		rule.TenantID, rule.ProjectID, eventID).Scan(&eventType, &payload)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(payload) == 0) {
		return eventkit.SubscriptionEvent{}, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	if err != nil {
		return eventkit.SubscriptionEvent{}, err
	}
	event, err := eventkit.ProjectScopedSubscriptionEvent(payload, rule.TenantID, rule.ProjectID, eventID, eventType)
	if err != nil || event.Resource.Type != "work_item" {
		return eventkit.SubscriptionEvent{}, missing("automation_event_not_found", "触发事件不存在或无法访问")
	}
	return event, nil
}

func (s *Store) ListAutomationRuns(ctx context.Context, actor Principal, projectID, ruleID string, input RecordPageQuery) (AutomationRunPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return AutomationRunPage{}, err
	}
	if input.Cursor != "" && !configIdentifier.MatchString(input.Cursor) {
		return AutomationRunPage{}, invalid("invalid_cursor", "自动化记录分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return AutomationRunPage{}, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return AutomationRunPage{}, err
	}
	if err := requireAutomationRuleHistory(ctx, tx, actor.TenantID, projectID, ruleID); err != nil {
		return AutomationRunPage{}, err
	}
	var before *int64
	if input.Cursor != "" {
		var position int64
		err := tx.QueryRowContext(ctx, `SELECT trigger_position FROM automation_runs
			WHERE (tenant_id, project_id, rule_id, id) = ($1,$2,$3,$4)`, actor.TenantID, projectID, ruleID, input.Cursor).Scan(&position)
		if errors.Is(err, sql.ErrNoRows) {
			return AutomationRunPage{}, invalid("invalid_cursor", "自动化记录分页标识无效")
		}
		if err != nil {
			return AutomationRunPage{}, err
		}
		before = &position
	}
	items, err := queryRows(ctx, tx, scanAutomationRun, `SELECT id, origin_kind, rule_id, rule_revision, COALESCE(trigger_event_id, ''),
		COALESCE(source_record_id::text,''), COALESCE(result_record_id::text,''), status, COALESCE(reason_code,''), processed_at, scheduled_for,
		COALESCE(source_node_id,''), COALESCE(source_node_attempt,0), COALESCE(source_status_id,''), source_entered_at,
		COALESCE(to_char(occurrence_date, 'YYYY-MM-DD'), ''), COALESCE(date_phase, ''), COALESCE(collection_batch_id::text, '')
		FROM automation_runs
		WHERE (tenant_id, project_id, rule_id) = ($1,$2,$3)
		AND ($4::bigint IS NULL OR (trigger_position,id) < ($4,$5)) ORDER BY trigger_position DESC,id DESC LIMIT $6`,
		actor.TenantID, projectID, ruleID, before, input.Cursor, limit+1)
	if err != nil {
		return AutomationRunPage{}, err
	}
	page := AutomationRunPage{Items: items}
	if len(items) > limit {
		page.Items, page.NextCursor = items[:limit], items[limit-1].ID
	}
	if err := loadAutomationRunChannelDeliveries(ctx, tx, actor.TenantID, projectID, page.Items); err != nil {
		return AutomationRunPage{}, err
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
