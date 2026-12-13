package automation

import (
	"context"
	"database/sql"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

// PreviewCollaborators access grants and work-item facts on the preview's read-only transaction.
type PreviewCollaborators struct {
	CheckGrant          func(context.Context, *sql.Tx, AutomationRuleRevision) error
	CheckChannel        func(context.Context, *sql.Tx, string, string, string) error
	CollectionAudience  func(context.Context, *sql.Tx, automationmodel.Actor, AutomationRuleRevision, int64) (automationmodel.CollectionPreviewAudience, error)
	LoadChannelReceipts func(context.Context, *sql.Tx, string, string, []automationmodel.AutomationRun) error
}
