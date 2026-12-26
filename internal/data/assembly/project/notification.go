package project

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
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

func NewChannelConfig(cfg conf.Config, key []byte) (notification.ChannelConfig, error) {
	channels, err := notification.NewChannelConfig(key, cfg.Webhook.NotificationWorkItemURLTemplate)
	if err != nil {
		return notification.ChannelConfig{}, &conf.ValidationError{Role: cfg.Role, Issues: []conf.Issue{{
			EnvVar:  "ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE",
			Message: "ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE must be a trusted HTTPS URL template with projectId and workItemId",
		}}}
	}
	addresses := cfg.HTTP.TenantAddresses
	return channels.WithOrganizationOrigin(func(ctx context.Context, tx *sql.Tx, tenantID string) (string, error) {
		return identity.OrganizationOriginTx(ctx, tx, addresses, tenantID)
	}), nil
}

func NewNotificationRepo(tx *platformdb.TxManager, channels notification.ChannelConfig, items *workitem.Service) *notification.Service {
	return NewNotificationService(tx, channels, planning.LoadRegionalHolidayLookupTx, items.Pipeline())
}

func NewDeliveryChannels(tx *platformdb.TxManager, channels notification.ChannelConfig) *notification.Service {
	return NewNotificationService(tx, channels, planning.LoadRegionalHolidayLookupTx, nil)
}

func NewNotificationMailSender(client *smtpmail.Client) notification.MailSender {
	// A typed nil would start the notification queue without SMTP.
	if client == nil {
		return nil
	}
	return client
}
