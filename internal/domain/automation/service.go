// Package automation owns automation rules, scheduling and execution receipts.
package automation

import (
	"database/sql"
	"errors"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/jobs"
)

type (
	actor                  = automationcontract.Actor
	AutomationAction       = automationcontract.AutomationAction
	AutomationCondition    = automationcontract.AutomationCondition
	AutomationRule         = automationcontract.AutomationRule
	AutomationRuleInput    = automationcontract.AutomationRuleInput
	AutomationTrigger      = automationcontract.AutomationTrigger
	AutomationSchedule     = automationcontract.AutomationSchedule
	AutomationTemplate     = automationcontract.AutomationTemplate
	automationRuleRevision = automationcontract.AutomationRuleRevision
	Collaborators          = automationcontract.Collaborators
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
	notificationWriter notificationcontract.Writer
}

func NewService(db *sql.DB, collaborators Collaborators, notificationWriter notificationcontract.Writer) *Service {
	return &Service{db: db, workerJobs: jobs.NewStore(db, jobs.Policy{}), collaborators: collaborators, notificationWriter: notificationWriter}
}

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func missing(code, message string) error  { return errs.NotFound(code, message) }

func invalidAutomationDefinition(message string) error {
	return errs.Invalid("invalid_automation_definition", message)
}
