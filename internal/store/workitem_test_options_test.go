package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

func init() {
	defaultTestWorkItemWriter = workitemfixture.DomainWriter()
}

// WorkItemServiceForTest composes the extracted workitem domain alongside a
// Store test fixture, attaching repo's notification and cross-space event hooks.
func WorkItemServiceForTest(repo *Store) *workitemfixture.Service {
	if repo.workItemWriter.AttachmentClaims == nil || repo.workItemWriter.Links == nil {
		repo.workItemWriter = workitemfixture.DomainWriter()
	}
	return workitemfixture.New(
		repo.db,
		workitemfixture.WithProjectEvents(workitemkit.ProjectEventWriterFunc(func(
			ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string,
			resource workitemkit.ProjectEventResource, data any,
		) error {
			principal, err := workItemPrincipalForTest(actor)
			if err != nil {
				return err
			}
			return AppendWorkItemProjectEventTx(ctx, tx, repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
		})),
		workitemfixture.WithLinkCollaborators(WorkItemLinkCollaborators(repo)),
		workitemfixture.WithRecordCommandEngine(WorkItemCommandEngine(repo)),
	)
}

// WorkItemActorForTest converts a Store test Principal into a workitemfixture.Actor.
func WorkItemActorForTest(principal Principal) workitemfixture.Actor {
	bearer, _ := principal.InstallationBearer()
	return workitemfixture.ActorFromCredentials(
		principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID, principal.RequestID, bearer,
	)
}

func workItemPrincipalForTest(actor workitemkit.Actor) (Principal, error) {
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
