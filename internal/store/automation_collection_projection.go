package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
)

const automationCollectionPreviewSampleLimit = 25

type AutomationCollectionSample struct {
	RecordID            string                                      `json:"recordId"`
	Title               string                                      `json:"title"`
	ActionStatus        string                                      `json:"actionStatus,omitempty"`
	ReasonCode          string                                      `json:"reasonCode,omitempty"`
	RecipientResolution []AutomationNotificationRecipientResolution `json:"recipientResolution,omitempty"`
}

type AutomationCollectionPreview struct {
	NextScheduledFor *time.Time                   `json:"nextScheduledFor,omitempty"`
	FilterDate       string                       `json:"filterDate,omitempty"`
	Samples          []AutomationCollectionSample `json:"samples"`
	Truncated        bool                         `json:"truncated"`
	ActionIssue      *ConfigurationIssue          `json:"actionIssue,omitempty"`
}

type AutomationCollectionBatch struct {
	ID             string     `json:"id"`
	RuleRevision   int64      `json:"ruleRevision"`
	OccurrenceDate string     `json:"occurrenceDate"`
	ScheduledFor   time.Time  `json:"scheduledFor"`
	Status         string     `json:"status"`
	MatchedCount   int        `json:"matchedCount"`
	SucceededCount int        `json:"succeededCount"`
	FailedCount    int        `json:"failedCount"`
	SkippedCount   int        `json:"skippedCount"`
	StartedAt      time.Time  `json:"startedAt"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
}

type AutomationCollectionBatchPage struct {
	Items      []AutomationCollectionBatch `json:"items"`
	NextCursor string                      `json:"nextCursor,omitempty"`
}

func (s *Store) PreviewAutomationCollection(ctx context.Context, actor Principal, projectID, ruleID string,
	expectedRevision *int64) (AutomationCollectionPreview, error) {
	if expectedRevision != nil && *expectedRevision < 1 {
		return AutomationCollectionPreview{}, invalid("invalid_revision", "请提供正整数规则修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	defer tx.Rollback()
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	if expectedRevision != nil && *expectedRevision != rule.Revision {
		return AutomationCollectionPreview{}, staleAutomationRule()
	}
	if rule.Trigger.EventType != automationCollectionEventType {
		return AutomationCollectionPreview{}, invalid("invalid_automation_preview_selector", "仅定时集合规则支持集合试算")
	}
	if _, err := readAutomationRuleGrant(ctx, tx, rule, false); err != nil {
		return AutomationCollectionPreview{}, err
	}
	callerAccess, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	if err := validateAutomationExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision,
		rule.Trigger, rule.Conditions, rule.Action); err != nil {
		return AutomationCollectionPreview{}, err
	}
	var result AutomationCollectionPreview
	if rule.Action.Kind == automationSendChannelMessage {
		if _, err := requireProjectNotificationChannel(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.ChannelID, false); err != nil {
			if automationDomainCode(err) != automationNotificationChannelUnavailableCode {
				return AutomationCollectionPreview{}, err
			}
			result.ActionIssue = &ConfigurationIssue{Code: automationNotificationChannelUnavailableCode, Message: err.Error()}
		}
	}
	if rule.Action.Kind == "create_record" {
		var disabled bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3) AND disabled
		)`, rule.TenantID, rule.ProjectID, rule.Action.TypeID).Scan(&disabled); err != nil {
			return AutomationCollectionPreview{}, err
		}
		if disabled {
			result.ActionIssue = &ConfigurationIssue{Code: workItemTypeDisabledCode, Message: workItemTypeDisabled().Error()}
		}
	}
	var scheduledFor sql.NullTime
	var filterDate string
	err = tx.QueryRowContext(ctx, `SELECT slot.scheduled_for, to_char(COALESCE(slot.local_date,
		($5::timestamptz AT TIME ZONE (r.trigger #>> '{collection,timeZone}'))::date), 'YYYY-MM-DD')
		FROM automation_rule_revisions r
		LEFT JOIN LATERAL automation_collection_occurrence(r.trigger->'collection', COALESCE(r.collection_active_since,r.created_at),
			$5::timestamptz, `+automationCollectionLastDateSQL+`, true) slot ON true
		WHERE (r.tenant_id,r.project_id,r.rule_id,r.revision) = ($1,$2,$3,$4)`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, time.Now().UTC()).Scan(&scheduledFor, &filterDate)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	if scheduledFor.Valid {
		when := scheduledFor.Time.UTC()
		result.NextScheduledFor = &when
	}
	for _, filter := range rule.Trigger.Collection.Filters {
		if filter.Kind == automationCollectionFilterDateWindow {
			result.FilterDate = filterDate
			break
		}
	}
	conditions, err := json.Marshal(rule.Conditions)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	filters, err := json.Marshal(rule.Trigger.Collection.Filters)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	result.Samples, err = queryRows(ctx, tx, scanAutomationCollectionSample, `SELECT item.id,item.title FROM records item
		WHERE (item.tenant_id,item.project_id,item.type_id) = ($1,$2,$3)
		AND `+authzsql.PublicRowVisible(authzsql.Table("item"), authzsql.Active)+`
		AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		AND `+automationConditionsMatchSQL("item", "$4::jsonb")+`
		AND `+automationCollectionFiltersMatchSQL("$7::jsonb", "$8::date", "$9::text")+`
		ORDER BY item.collection_position LIMIT $10`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID,
		string(conditions), callerAccess.memberID(), callerAccess.admin, string(filters), filterDate, rule.Trigger.Collection.TimeZone,
		automationCollectionPreviewSampleLimit+1)
	if err != nil {
		return AutomationCollectionPreview{}, err
	}
	result.Truncated = len(result.Samples) > automationCollectionPreviewSampleLimit
	if result.Truncated {
		result.Samples = result.Samples[:automationCollectionPreviewSampleLimit]
	}
	if rule.Action.Kind == automationSendChannelMessage && result.ActionIssue == nil {
		for i := range result.Samples {
			result.Samples[i].ActionStatus = "would_apply"
		}
	}
	if rule.Action.Kind == automationSendNotification && len(result.Samples) > 0 {
		ids := make([]string, len(result.Samples))
		for i, sample := range result.Samples {
			ids[i] = sample.RecordID
		}
		sources, err := queryRows(ctx, tx, scanRecord, recordQuery+`
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, rule.TenantID, rule.ProjectID, ids)
		if err != nil {
			return AutomationCollectionPreview{}, err
		}
		plans, err := resolveAutomationNotificationRecipients(ctx, callerAccess, sources, rule.Action, automationNotificationNodeOrigin{})
		if err != nil {
			return AutomationCollectionPreview{}, err
		}
		for i := range result.Samples {
			sample := &result.Samples[i]
			plan := plans[sample.RecordID]
			sample.RecipientResolution = plan.resolution
			if len(plan.recipients) != 0 {
				sample.ActionStatus = "would_apply"
			} else {
				sample.ActionStatus = "skipped"
				sample.ReasonCode = automationNotificationNoRecipientsCode
			}
		}
	}
	return result, tx.Commit()
}

func scanAutomationCollectionSample(row scanner) (AutomationCollectionSample, error) {
	var result AutomationCollectionSample
	err := row.Scan(&result.RecordID, &result.Title)
	return result, err
}

func (s *Store) ListAutomationCollectionBatches(ctx context.Context, actor Principal, projectID, ruleID string,
	input RecordPageQuery) (AutomationCollectionBatchPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return AutomationCollectionBatchPage{}, err
	}
	if input.Cursor != "" {
		parsed, err := uuid.Parse(input.Cursor)
		if err != nil || parsed.String() != input.Cursor {
			return AutomationCollectionBatchPage{}, invalidAutomationCollectionCursor()
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return AutomationCollectionBatchPage{}, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return AutomationCollectionBatchPage{}, err
	}
	if err := requireAutomationRuleHistory(ctx, tx, actor.TenantID, projectID, ruleID); err != nil {
		return AutomationCollectionBatchPage{}, err
	}
	var before *time.Time
	if input.Cursor != "" {
		var date time.Time
		err := tx.QueryRowContext(ctx, `SELECT occurrence_date FROM automation_collection_batches
			WHERE (tenant_id,project_id,rule_id,id) = ($1,$2,$3,$4::uuid)`, actor.TenantID, projectID, ruleID, input.Cursor).Scan(&date)
		if errors.Is(err, sql.ErrNoRows) {
			return AutomationCollectionBatchPage{}, invalidAutomationCollectionCursor()
		}
		if err != nil {
			return AutomationCollectionBatchPage{}, err
		}
		before = &date
	}
	items, err := queryRows(ctx, tx, scanAutomationCollectionBatch, `SELECT id::text,rule_revision,
		to_char(occurrence_date,'YYYY-MM-DD'),scheduled_for,status,matched_count,succeeded_count,failed_count,skipped_count,started_at,finished_at
		FROM automation_collection_batches WHERE (tenant_id,project_id,rule_id) = ($1,$2,$3)
		AND ($4::date IS NULL OR (occurrence_date,id) < ($4::date,NULLIF($5,'')::uuid))
		ORDER BY occurrence_date DESC,id DESC LIMIT $6`, actor.TenantID, projectID, ruleID, before, input.Cursor, limit+1)
	if err != nil {
		return AutomationCollectionBatchPage{}, err
	}
	page := AutomationCollectionBatchPage{Items: items}
	if len(items) > limit {
		page.Items, page.NextCursor = items[:limit], items[limit-1].ID
	}
	return page, tx.Commit()
}

func invalidAutomationCollectionCursor() error {
	return invalid("invalid_cursor", "自动化集合批次分页标识无效")
}

func scanAutomationCollectionBatch(row scanner) (AutomationCollectionBatch, error) {
	var result AutomationCollectionBatch
	var finishedAt sql.NullTime
	err := row.Scan(&result.ID, &result.RuleRevision, &result.OccurrenceDate, &result.ScheduledFor, &result.Status,
		&result.MatchedCount, &result.SucceededCount, &result.FailedCount, &result.SkippedCount, &result.StartedAt, &finishedAt)
	result.ScheduledFor, result.StartedAt = result.ScheduledFor.UTC(), result.StartedAt.UTC()
	if finishedAt.Valid {
		when := finishedAt.Time.UTC()
		result.FinishedAt = &when
	}
	return result, err
}
