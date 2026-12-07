package store_test

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/planningfixture"
	"ones.local/backend/internal/testworld/searchfixture"
)

func definitionServiceForTest(repo *store.Store) *definitionfixture.Service {
	store.AttachSpaceAuditWriterForTest(repo, definitionfixture.AppendSpaceEventTx)
	return definitionfixture.New(store.DefinitionDBForTest(repo), authorizeDefinitionProjectBusinessLinesForTest)
}

func definitionActorForTest(principal store.Principal) definitionfixture.Actor {
	subject, err := principal.AuthorizationSubject()
	if principal.IsApplication() && err != nil {
		installationID := principal.InstallationID
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, _ = authz.NewInstallationSubject(principal.TenantID, principal.AppID, installationID)
		if principal.MemberID != "" {
			member, _ := authz.NewMemberSubject(principal.TenantID, principal.MemberID)
			subject, _ = authz.NewDelegatedSubject(subject, member)
		}
	}
	bearer, _ := principal.InstallationBearer()
	return definitionfixture.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func authorizeDefinitionProjectBusinessLinesForTest(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID string) error {
	principal := store.Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.IsApplication() {
		var err error
		principal, err = store.PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return err
		}
	}
	return store.AuthorizeProjectBusinessLinesTx(ctx, tx, principal, projectID)
}

func newDefinitionTestStore(conn *sql.DB, options ...store.StoreOption) *store.Store {
	return store.New(conn, append(options,
		store.WithSpaceAuditWriter(definitionfixture.AppendSpaceEventTx),
		store.WithSearchWriter(searchfixture.Writer()),
		store.WithPlanningWriter(planningfixture.NewDateRuleBindingsWriter(planningkit.ProjectEventWriterFunc(store.AppendPlanningProjectEventTx))),
	)...)
}
