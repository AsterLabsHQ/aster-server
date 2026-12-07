package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func DefinitionDBForTest(s *Store) *sql.DB { return s.db }

// AttachSpaceAuditWriterForTest completes a pre-existing Store fixture before
// it starts using Definition. Some suites supply their own Store options.
func AttachSpaceAuditWriterForTest(s *Store, writer definitionkit.SpaceAuditWriter) {
	if s.spaceAuditWriter == nil {
		s.spaceAuditWriter = writer
	}
}

// DefinitionServiceForTest composes the production Definition domain service
// wired to repo's database pool and event/work-item collaborators for store tests.
func DefinitionServiceForTest(repo *Store) *definitionfixture.Service {
	AttachSpaceAuditWriterForTest(repo, definitionfixture.AppendSpaceEventTx)
	return definitionfixture.New(
		repo.db,
		authorizeDefinitionProjectBusinessLinesForTest,
		definitionfixture.WithPlanningWriter(definitionfixture.NewPlanningWriter(planningkit.ProjectEventWriterFunc(AppendPlanningProjectEventTx))),
		definitionfixture.WithCrossSpaceHooks(CrossSpaceServiceForTest(repo).Hooks()),
		definitionfixture.WithRecordNumberSeriesWriter(PersistRecordNumberSeriesTx),
		definitionfixture.WithTemplateSampleSeeder(DefinitionTemplateSampleSeeder(repo)),
		definitionfixture.WithProjectRoleDefaultCollaborator(DefinitionRoleDefaultCollaborator()),
		definitionfixture.WithWorkflowUpgradeBatchExecutor(DefinitionWorkflowUpgradeExecutor(repo)),
		definitionfixture.WithConfigRuntime(DefinitionConfigRuntime()),
		definitionfixture.WithProjectEventAppender(definitionProjectEventAppenderForTest(repo)),
		definitionfixture.WithProjectMemberWorkItemCleanup(definitionProjectMemberCleanupForTest{repo: repo}),
	)
}

func DefinitionActorForTest(principal Principal) definitionfixture.Actor {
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

func definitionPrincipalForTest(actor definitionfixture.Actor) (Principal, error) {
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.IsApplication() {
		var err error
		principal, err = PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return Principal{}, err
		}
		principal.RequestID = actor.RequestID
	}
	return principal, nil
}

func authorizeDefinitionProjectBusinessLinesForTest(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID string) error {
	principal, err := definitionPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return AuthorizeProjectBusinessLinesTx(ctx, tx, principal, projectID)
}

func definitionProjectEventAppenderForTest(repo *Store) definitionfixture.ProjectEventAppender {
	return func(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID, eventType string, resource definitionkit.SpaceEventResource, data any) error {
		principal, err := definitionPrincipalForTest(actor)
		if err != nil {
			return err
		}
		return AppendDefinitionProjectEventTx(ctx, tx, repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	}
}

type definitionProjectMemberCleanupForTest struct {
	repo *Store
}

func (c definitionProjectMemberCleanupForTest) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return ClearInactiveMemberAssignmentsTx(ctx, tx, c.repo, principal, projectID, memberID)
}

func (c definitionProjectMemberCleanupForTest) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return ClearMemberRecordRolesTx(ctx, tx, c.repo, principal, projectID, memberID)
}

func (c definitionProjectMemberCleanupForTest) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definitionfixture.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return InvalidateMemberNodeVotesTx(ctx, tx, c.repo, principal, projectID, memberID)
}

func (c definitionProjectMemberCleanupForTest) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}
