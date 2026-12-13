package data

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewNotificationService connects the notification domain to transaction-bound
// authority and projection owned by the corresponding domains and queries.
func NewNotificationService(tx *platformdb.TxManager, config notification.ChannelConfig, holidays func(context.Context, *sql.Tx, string) (*planningbiz.RegionalHolidayLookup, error), workItems workitemtx.RecordPipeline) *notification.Service {
	digests := querymetrics.NotificationDigestRenderer{RegionalHolidays: holidays}
	return notification.NewService(tx, config, notification.ChannelCollaborators{
		AuthorizeSpace:       definition.AuthorizeSpaceNotificationChannelsTx,
		AuthorizeProject:     definition.AuthorizeProjectNotificationChannelsTx,
		AppendAudit:          definition.AppendNotificationChannelAuditTx,
		CheckAutomationGrant: automation.CheckNotificationAutomationGrantTx,
		LoadMetricDigest:     digests.LoadChannelTx,
		ReadPublicFormulas:   queryworkitem.ReadNotificationChannelFormulasTx,
		Inbox: notification.InboxCollaborators{
			Authorize:          identity.AuthorizeMemberNotificationTx,
			ProjectFields:      queryworkitem.ProjectNotificationFieldsTx,
			NodeLinkVisible:    workitem.NotificationNodeLinkVisibleTx,
			RecycleLinkVisible: workitem.NotificationRecycleLinkVisibleTx,
			MintActions:        workitem.MintNotificationActions(workItems),
			RenderMetricDigest: digests.RenderInboxTx,
		},
	})
}
