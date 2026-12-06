package store

import (
	"context"
	"database/sql"
	"testing"

	"ones.local/backend/internal/testworld/notificationfixture"
)

func NewTestNotificationStore(t *testing.T, db *sql.DB) *Store {
	t.Helper()
	repo, _ := NewTestNotificationChannelStore(t, db, nil, "", nil)
	return repo
}

func NewTestNotificationChannelStore(t *testing.T, db *sql.DB, signingKey []byte, workItemURL string,
	validateEndpoint func(context.Context, string) error,
) (*Store, *notificationfixture.Service) {
	t.Helper()
	config, err := notificationfixture.NewChannelConfig(signingKey, workItemURL)
	if err != nil {
		t.Fatal(err)
	}
	if validateEndpoint != nil {
		config = config.WithEndpointValidator(validateEndpoint)
	}
	service := notificationfixture.New(db, config, notificationfixture.ChannelCollaborators{
		AuthorizeSpace:       AuthorizeSpaceNotificationChannelsTx,
		AuthorizeProject:     AuthorizeProjectNotificationChannelsTx,
		AppendAudit:          AppendNotificationChannelAuditTx,
		CheckAutomationGrant: CheckNotificationAutomationGrantTx,
		LoadMetricDigest:     LoadNotificationMetricDigestTx(nil),
		ReadPublicFormulas:   ReadNotificationChannelFormulasTx,
		Inbox: notificationfixture.InboxCollaborators{
			Authorize:          AuthorizeMemberNotificationTx,
			ProjectFields:      ProjectNotificationFieldsTx,
			NodeLinkVisible:    NotificationNodeLinkVisibleTx,
			RecycleLinkVisible: NotificationRecycleLinkVisibleTx,
			MintActions:        MintMemberNotificationActionsTx,
			RenderMetricDigest: RenderMemberNotificationMetricDigestTx(nil),
		},
	})
	repo := New(db, WithNotificationChannelsService(service),
		WithNotificationInboxService(service),
		WithNotificationIntentReader(service.NotificationActionSeedTx, service.CheckNotificationActionCandidateTx),
		WithNotificationWriter(notificationfixture.Writer()))
	return repo, service
}
