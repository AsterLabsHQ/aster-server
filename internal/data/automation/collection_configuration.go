package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
)

func assignAutomationCollection(ctx context.Context, tx *sql.Tx, rule *automationRuleRevision, previous int64) error {
	if rule.Trigger.Collection == nil {
		return nil
	}
	rule.CollectionGeneration = sql.NullInt64{Int64: rule.Revision, Valid: true}
	var alreadyEnabled bool
	if previous > 0 {
		prior, err := loadAutomationRule(ctx, tx, rule.TenantID, rule.ProjectID, rule.ID)
		if err != nil {
			return err
		}
		if prior.CollectionGeneration.Valid && prior.InstallationID == rule.InstallationID && prior.AuthorizationID == rule.AuthorizationID &&
			prior.AssignmentGeneration == rule.AssignmentGeneration &&
			sameAutomationCollectionCalendar(prior.Trigger, rule.Trigger) {
			same, err := sameAutomationCollectionWork(ctx, tx, prior.AutomationRule, rule.AutomationRule)
			if err != nil {
				return err
			}
			if same {
				rule.CollectionGeneration = prior.CollectionGeneration
				rule.CollectionActiveSince = prior.CollectionActiveSince
				alreadyEnabled = prior.Enabled
			}
		}
	}
	if !rule.Enabled || alreadyEnabled {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	rule.CollectionActiveSince = sql.NullTime{Time: now.UTC(), Valid: true}
	return nil
}

func sameAutomationCollectionCalendar(left, right AutomationTrigger) bool {
	if left.Collection == nil || right.Collection == nil || left.TypeID != right.TypeID {
		return false
	}
	a, b := left.Collection, right.Collection
	// A clock edit moves the next occurrence within its local date and
	// retains the previously enrolled batch and occurrence identities.
	return a.Frequency == b.Frequency && a.Every == b.Every && a.StartDate == b.StartDate && a.EndDate == b.EndDate &&
		a.TimeZone == b.TimeZone && a.Weekday == b.Weekday && a.MonthDay == b.MonthDay
}

func sameAutomationCollectionWork(ctx context.Context, tx *sql.Tx, left, right automationbiz.AutomationRule) (bool, error) {
	leftFilters, rightFilters := left.Trigger.Collection.Filters, right.Trigger.Collection.Filters
	if (len(leftFilters) == 0) != (len(rightFilters) == 0) {
		return false, nil
	}
	if left.EffectiveConditionMatch() != right.EffectiveConditionMatch() {
		return false, nil
	}
	sameConditions, err := sameAutomationConditions(ctx, tx, left.Conditions, right.Conditions)
	if err != nil || !sameConditions {
		return false, err
	}
	a, err := json.Marshal(left.EffectiveActions())
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(right.EffectiveActions())
	if err != nil {
		return false, err
	}
	if len(leftFilters) == 0 {
		leftFilters, rightFilters = nil, nil
	}
	filtersA, err := json.Marshal(leftFilters)
	if err != nil {
		return false, err
	}
	filtersB, err := json.Marshal(rightFilters)
	if err != nil {
		return false, err
	}
	var same bool
	// Each filter is ANDed. The selectors inside each filter are sets.
	err = tx.QueryRowContext(ctx, `SELECT $1::jsonb = $2::jsonb AND
		$3::jsonb @> $4::jsonb AND $4::jsonb @> $3::jsonb`, string(a), string(b), string(filtersA), string(filtersB)).Scan(&same)
	return same, err
}
