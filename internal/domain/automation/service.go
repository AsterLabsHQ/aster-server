// Package automation owns automation rules, scheduling and execution receipts.
package automation

import (
	"database/sql"
	"errors"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/notificationkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/jobs"
)

type (
	actor                  = automationkit.Actor
	AutomationAction       = automationkit.AutomationAction
	AutomationCondition    = automationkit.AutomationCondition
	AutomationRule         = automationkit.AutomationRule
	AutomationRuleInput    = automationkit.AutomationRuleInput
	AutomationTrigger      = automationkit.AutomationTrigger
	AutomationSchedule     = automationkit.AutomationSchedule
	AutomationTemplate     = automationkit.AutomationTemplate
	automationRuleRevision = automationkit.AutomationRuleRevision
	Collaborators          = automationkit.Collaborators
	scanner                = platformdb.RowScanner
)

const (
	automationSendChannelMessage = "send_channel_message"
	automationSendMetricDigest   = "send_metric_digest"
)

var errMissingNotificationWriter = errors.New("notification writer is required")

type Service struct {
	db                 *sql.DB
	workerJobs         *jobs.Store
	collaborators      Collaborators
	notificationWriter notificationkit.Writer
}

func NewService(db *sql.DB, collaborators Collaborators, notificationWriter notificationkit.Writer) *Service {
	return &Service{db: db, workerJobs: jobs.NewStore(db, jobs.Policy{}), collaborators: collaborators, notificationWriter: notificationWriter}
}

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func missing(code, message string) error  { return errs.NotFound(code, message) }

func invalidAutomationDefinition(message string) error {
	return errs.Invalid("invalid_automation_definition", message)
}
