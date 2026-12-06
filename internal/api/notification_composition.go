package api

import (
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewNotificationService connects the notification domain to transaction-bound
// authority and projection owned by the remaining legacy packages.
func NewNotificationService(tx *platformdb.TxManager, config notification.ChannelConfig, holidays store.RegionalHolidayReader) *notification.Service {
	return notification.NewService(tx, config, notification.ChannelCollaborators{
		AuthorizeSpace:       store.AuthorizeSpaceNotificationChannelsTx,
		AuthorizeProject:     store.AuthorizeProjectNotificationChannelsTx,
		AppendAudit:          definition.AppendNotificationChannelAuditTx,
		CheckAutomationGrant: store.CheckNotificationAutomationGrantTx,
		LoadMetricDigest:     store.LoadNotificationMetricDigestTx(holidays),
		ReadPublicFormulas:   store.ReadNotificationChannelFormulasTx,
		Inbox: notification.InboxCollaborators{
			Authorize:          store.AuthorizeMemberNotificationTx,
			ProjectFields:      store.ProjectNotificationFieldsTx,
			NodeLinkVisible:    store.NotificationNodeLinkVisibleTx,
			RecycleLinkVisible: store.NotificationRecycleLinkVisibleTx,
			MintActions:        store.MintMemberNotificationActionsTx,
			RenderMetricDigest: store.RenderMemberNotificationMetricDigestTx(holidays),
		},
	})
}
