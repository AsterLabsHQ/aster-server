package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/workitemkit"
)

func NewTestNotificationStore(t *testing.T, db *sql.DB) (*Store, *notificationfixture.Service) {
	t.Helper()
	return NewTestNotificationChannelStore(t, db, nil, "", nil)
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
	var repo *Store
	service := notificationfixture.New(db, config, notificationfixture.ChannelCollaborators{
		AuthorizeSpace:       AuthorizeSpaceNotificationChannelsTx,
		AuthorizeProject:     AuthorizeProjectNotificationChannelsTx,
		AppendAudit:          definitionfixture.AppendNotificationChannelAuditTx,
		CheckAutomationGrant: CheckNotificationAutomationGrantTx,
		LoadMetricDigest:     LoadNotificationMetricDigestTx(nil),
		ReadPublicFormulas:   ReadNotificationChannelFormulasTx,
		Inbox: notificationfixture.InboxCollaborators{
			Authorize:          AuthorizeMemberNotificationTx,
			ProjectFields:      ProjectNotificationFieldsTx,
			NodeLinkVisible:    NotificationNodeLinkVisibleTx,
			RecycleLinkVisible: NotificationRecycleLinkVisibleTx,
			MintActions: func(ctx context.Context, tx *sql.Tx, subject authz.Subject,
				candidates []notificationkit.NodeActionCandidate, expires time.Time,
			) (map[string][]NotificationAction, error) {
				if repo != nil {
					ctx = repo.withWorkItemWriter(ctx)
				}
				return MintMemberNotificationActionsTx(ctx, tx, subject, candidates, expires)
			},
			RenderMetricDigest: RenderMemberNotificationMetricDigestTx(nil),
		},
	})
	repo = NewTestAutomationStore(db, WithNotificationWriter(notificationfixture.Writer()))
	testNotificationIntentReaders.Store(repo, workitemkit.NotificationIntentReader{
		Seed:           service.NotificationActionSeedTx,
		CheckCandidate: service.CheckNotificationActionCandidateTx,
	})
	return repo, service
}
