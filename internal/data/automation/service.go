// Package automation owns automation rules, scheduling and execution receipts.
package automation

import (
	"database/sql"
	"errors"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

type (
	actor                  = automationmodel.Actor
	AutomationAction       = automationmodel.AutomationAction
	AutomationCondition    = automationmodel.AutomationCondition
	AutomationTrigger      = automationmodel.AutomationTrigger
	AutomationSchedule     = automationmodel.AutomationSchedule
	AutomationTemplate     = automationmodel.AutomationTemplate
	automationRuleRevision = automationtx.AutomationRuleRevision
	Collaborators          = automationtx.Collaborators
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
	notificationWriter notificationtx.Writer
}

func NewService(db *sql.DB, collaborators Collaborators, notificationWriter notificationtx.Writer) *Service {
	return &Service{db: db, workerJobs: jobs.NewStore(db, jobs.Policy{}), collaborators: collaborators, notificationWriter: notificationWriter}
}

func invalid(code, message string) error { return errs.Invalid(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }

func invalidAutomationDefinition(message string) error {
	return errs.Invalid("invalid_automation_definition", message)
}
