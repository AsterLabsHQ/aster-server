package automation

import (
	"database/sql"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

type AutomationRuleRevision struct {
	automationmodel.AutomationRule
	TenantID              string
	AuthorizationID       int64
	AssignmentGeneration  int64
	PublisherID           string
	StartPosition         int64
	RecurrenceGeneration  sql.NullInt64 `json:"-"`
	RecurrenceStartedAt   sql.NullTime  `json:"-"`
	RecurrenceActiveSince sql.NullTime  `json:"-"`
	CollectionGeneration  sql.NullInt64 `json:"-"`
	CollectionActiveSince sql.NullTime  `json:"-"`
	ScheduleGeneration    sql.NullInt64 `json:"-"`
	ScheduleActiveSince   sql.NullTime  `json:"-"`
}
