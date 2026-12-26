package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type (
	AutomationCollectionSample = automationmodel.AutomationCollectionSample
	AutomationCollectionBatch  = automationmodel.AutomationCollectionBatch
)

const automationCollectionPreviewSampleLimit = 25

const automationCollectionLastDateSQL = `(SELECT max(previous.occurrence_date) FROM automation_collection_batches previous
	WHERE (previous.tenant_id, previous.project_id, previous.rule_id, previous.generation) =
	(r.tenant_id, r.project_id, r.rule_id, r.collection_generation))`

func (s *Service) PreviewAutomationCollection(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string,
	expectedRevision *int64) (automationbiz.AutomationCollectionPreview, error) {
	if expectedRevision != nil && *expectedRevision < 1 {
		return automationbiz.AutomationCollectionPreview{}, invalid("invalid_revision", "请提供正整数规则修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	defer tx.Rollback()
	configRevision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	if expectedRevision != nil && *expectedRevision != rule.Revision {
		return automationbiz.AutomationCollectionPreview{}, staleAutomationRule()
	}
	if rule.Trigger.EventType != previewCollectionEvent {
		return automationbiz.AutomationCollectionPreview{}, invalid("invalid_automation_preview_selector", "仅定时集合规则支持集合试算")
	}
	if err := s.collaborators.Preview.CheckGrant(ctx, tx, rule); err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	audience, err := s.collaborators.Preview.CollectionAudience(ctx, tx, actor, rule, configRevision)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	var result automationbiz.AutomationCollectionPreview
	actions := rule.EffectiveActions()
	var hasChannelAction, hasNotificationAction bool
	for _, action := range actions {
		if action.Kind == "send_channel_message" {
			hasChannelAction = true
			if result.ActionIssue == nil {
				if err := s.collaborators.Preview.CheckChannel(ctx, tx, rule.TenantID, rule.ProjectID, action.ChannelID); err != nil {
					if previewDomainCode(err) != previewChannelUnavailable {
						return automationbiz.AutomationCollectionPreview{}, err
					}
					result.ActionIssue = &automationmodel.AutomationCollectionActionIssue{Code: previewChannelUnavailable, Message: err.Error()}
				}
			}
		}
		if action.Kind == "create_record" && result.ActionIssue == nil {
			var disabled bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3) AND disabled
			)`, rule.TenantID, rule.ProjectID, action.TypeID).Scan(&disabled); err != nil {
				return automationbiz.AutomationCollectionPreview{}, err
			}
			if disabled {
				result.ActionIssue = &automationmodel.AutomationCollectionActionIssue{Code: "work_item_type_disabled", Message: "此工作项类型已停用，无法新建工作项"}
			}
		}
		if action.Kind == "send_notification" {
			hasNotificationAction = true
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
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, clock.System().Now()).Scan(&scheduledFor, &filterDate)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	if scheduledFor.Valid {
		when := scheduledFor.Time.UTC()
		result.NextScheduledFor = &when
	}
	for _, filter := range rule.Trigger.Collection.Filters {
		if filter.Kind == "date_window" {
			result.FilterDate = filterDate
			break
		}
	}
	expandedConditions, err := s.expandAutomationConditionOptions(ctx, tx, rule, rule.Conditions)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	conditions, err := json.Marshal(expandedConditions)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	filters, err := json.Marshal(rule.Trigger.Collection.Filters)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT item.id,item.title FROM records item
		CROSS JOIN (SELECT $4::jsonb AS predicates, $11::text AS match_mode) automation_condition
		CROSS JOIN (SELECT $7::jsonb AS filters, $8::date AS anchor_date, $9::text AS time_zone) collection_input
		WHERE (item.tenant_id,item.project_id,item.type_id) = ($1,$2,$3)
		AND item.terminated_at IS NULL AND item.frozen_at IS NULL
		AND `+authzsql.PublicRowVisible(authzsql.Table("item"), authzsql.Active)+`
		AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		AND `+automationConditionsPredicateSQL+`
		AND `+automationCollectionFilterPredicateSQL+`
		ORDER BY item.collection_position LIMIT $10`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID,
		string(conditions), audience.MemberID, audience.Administrator, string(filters), filterDate, rule.Trigger.Collection.TimeZone,
		automationCollectionPreviewSampleLimit+1, rule.EffectiveConditionMatch())
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	result.Samples, err = platformdb.ScanRows(rows, scanAutomationCollectionSample)
	if err != nil {
		return automationbiz.AutomationCollectionPreview{}, err
	}
	result.Truncated = len(result.Samples) > automationCollectionPreviewSampleLimit
	if result.Truncated {
		result.Samples = result.Samples[:automationCollectionPreviewSampleLimit]
	}
	// Resolve recipients after simulated assignments on the bounded, visible sample.
	if automationmodel.RequiresAssignment(actions) && len(result.Samples) > 0 {
		scoped, origin, err := s.loadAutomationRuleExecution(ctx, tx, rule, false)
		if err != nil {
			return automationbiz.AutomationCollectionPreview{}, err
		}
		for i := range result.Samples {
			sample := &result.Samples[i]
			source, err := s.automationSourceRecord(scoped, tx, origin, rule, sample.RecordID)
			if err != nil {
				return automationbiz.AutomationCollectionPreview{}, err
			}
			// The sample query already applied the filters and conditions.
			reason, err := checkAutomationSource(scoped, tx, rule, source, 0)
			if err != nil {
				return automationbiz.AutomationCollectionPreview{}, err
			}
			if reason != "" {
				sample.ActionStatus = "skipped"
				for _, action := range actions {
					sample.Steps = append(sample.Steps, automationmodel.AutomationPreviewStep{Kind: action.Kind, Status: "skipped", ReasonCode: reason})
				}
				continue
			}
			var preview automationbiz.AutomationPreview
			if err := s.previewAutomationSteps(scoped, tx, origin, rule, configRevision, source, automationRunTrigger{}, &preview); err != nil {
				return automationbiz.AutomationCollectionPreview{}, err
			}
			sample.Steps = preview.Steps
			if preview.Status != "failed" && result.ActionIssue == nil {
				sample.ActionStatus = preview.Status
			}
			for _, step := range sample.Steps {
				if step.Kind == automationSendNotification {
					sample.RecipientResolution = step.RecipientResolution
				}
			}
		}
		return result, tx.Commit()
	}
	if hasChannelAction && result.ActionIssue == nil {
		for i := range result.Samples {
			result.Samples[i].ActionStatus = "would_apply"
		}
	}
	if hasNotificationAction && len(result.Samples) > 0 {
		ids := make([]string, len(result.Samples))
		for i, sample := range result.Samples {
			ids[i] = sample.RecordID
		}
		plans, err := audience.ResolveRecipients(ctx, ids)
		if err != nil {
			return automationbiz.AutomationCollectionPreview{}, err
		}
		for i := range result.Samples {
			sample := &result.Samples[i]
			plan := plans[sample.RecordID]
			sample.RecipientResolution = plan.Resolution
			if plan.HasRecipients {
				if result.ActionIssue == nil {
					sample.ActionStatus = "would_apply"
				}
			} else if len(actions) == 1 {
				sample.ActionStatus = "skipped"
				sample.ReasonCode = "automation_notification_no_recipients"
			} else if result.ActionIssue == nil {
				sample.ActionStatus = "would_apply"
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

func (s *Service) ListAutomationCollectionBatches(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string,
	input automationmodel.RecordPageQuery) (automationbiz.AutomationCollectionBatchPage, error) {
	limit, err := projectionPageLimit(input.Limit)
	if err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	if input.Cursor != "" {
		parsed, err := uuid.Parse(input.Cursor)
		if err != nil || parsed.String() != input.Cursor {
			return automationbiz.AutomationCollectionBatchPage{}, invalidAutomationCollectionCursor()
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	defer tx.Rollback()
	if _, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	if err := requireAutomationRuleHistory(ctx, tx, actor.TenantID, projectID, ruleID); err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	var before *time.Time
	if input.Cursor != "" {
		var date time.Time
		err := tx.QueryRowContext(ctx, `SELECT occurrence_date FROM automation_collection_batches
			WHERE (tenant_id,project_id,rule_id,id) = ($1,$2,$3,$4::uuid)`, actor.TenantID, projectID, ruleID, input.Cursor).Scan(&date)
		if errors.Is(err, sql.ErrNoRows) {
			return automationbiz.AutomationCollectionBatchPage{}, invalidAutomationCollectionCursor()
		}
		if err != nil {
			return automationbiz.AutomationCollectionBatchPage{}, err
		}
		before = &date
	}
	rows, err := tx.QueryContext(ctx, `SELECT id::text,rule_revision,
		to_char(occurrence_date,'YYYY-MM-DD'),scheduled_for,status,matched_count,succeeded_count,failed_count,skipped_count,started_at,finished_at
		FROM automation_collection_batches WHERE (tenant_id,project_id,rule_id) = ($1,$2,$3)
		AND ($4::date IS NULL OR (occurrence_date,id) < ($4::date,NULLIF($5,'')::uuid))
		ORDER BY occurrence_date DESC,id DESC LIMIT $6`, actor.TenantID, projectID, ruleID, before, input.Cursor, limit+1)
	if err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	items, err := platformdb.ScanRows(rows, scanAutomationCollectionBatch)
	if err != nil {
		return automationbiz.AutomationCollectionBatchPage{}, err
	}
	page := automationbiz.AutomationCollectionBatchPage{Items: items}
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
