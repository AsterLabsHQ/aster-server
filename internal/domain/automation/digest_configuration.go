package automation

import (
	"context"
	"database/sql"
	"time"
)

func assignAutomationSchedule(ctx context.Context, tx *sql.Tx, rule *automationRuleRevision, previous int64) error {
	if rule.Trigger.Schedule == nil {
		return nil
	}
	rule.ScheduleGeneration = sql.NullInt64{Int64: rule.Revision, Valid: true}
	var continuouslyEnabled bool
	if previous > 0 {
		prior, err := loadAutomationRule(ctx, tx, rule.TenantID, rule.ProjectID, rule.ID)
		if err != nil {
			return err
		}
		if prior.ScheduleGeneration.Valid && prior.InstallationID == rule.InstallationID && prior.AuthorizationID == rule.AuthorizationID &&
			sameAutomationScheduleCalendar(*prior.Trigger.Schedule, *rule.Trigger.Schedule) {
			rule.ScheduleGeneration = prior.ScheduleGeneration
			rule.ScheduleActiveSince = prior.ScheduleActiveSince
			continuouslyEnabled = prior.Enabled
		}
	}
	if !rule.Enabled || continuouslyEnabled {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	rule.ScheduleActiveSince = sql.NullTime{Time: now.UTC(), Valid: true}
	return nil
}

func sameAutomationScheduleCalendar(left, right AutomationSchedule) bool {
	// Moving the clock or changing the digest leaves completed local dates consumed.
	left.LocalTime, right.LocalTime = "", ""
	return left == right
}
