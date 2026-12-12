package api

import (
	"context"
	"database/sql"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewNotificationService connects the notification domain to transaction-bound
// authority and projection owned by the corresponding domains and queries.
func NewNotificationService(tx *platformdb.TxManager, config notification.ChannelConfig, holidays func(context.Context, *sql.Tx, string) (*planning.RegionalHolidayLookup, error), workItems workitemcontract.RecordPipeline) *notification.Service {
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
