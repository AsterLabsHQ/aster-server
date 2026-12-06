package store

import (
	"context"
	"database/sql"
	"testing"

	"ones.local/backend/internal/testworld/notificationfixture"
)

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
	channels := notificationfixture.New(db, config, notificationfixture.ChannelCollaborators{
		AuthorizeSpace:       AuthorizeSpaceNotificationChannelsTx,
		AuthorizeProject:     AuthorizeProjectNotificationChannelsTx,
		AppendAudit:          AppendNotificationChannelAuditTx,
		CheckAutomationGrant: CheckNotificationAutomationGrantTx,
		LoadMetricDigest:     LoadNotificationMetricDigestTx(nil),
		ReadPublicFormulas:   ReadNotificationChannelFormulasTx,
	})
	repo := New(db, WithNotificationChannelsService(channels, config.WorkItemURL()),
		WithNotificationChannelWriter(notificationfixture.EnqueueChannelDeliveryTx, notificationfixture.CancelRuleChannelDeliveriesTx))
	return repo, channels
}
