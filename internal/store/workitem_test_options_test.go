package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

func init() {
	defaultTestWorkItemWriter = workitemfixture.DomainWriter()
	defaultTestWorkItemPipelineFactory = func(repo *Store) workitemkit.RecordPipeline {
		return WorkItemServiceForTest(repo).Pipeline()
	}
}

type workItemTestEventWriter struct {
	repo *Store
}

func (w workItemTestEventWriter) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
	return w.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (w workItemTestEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any, changes []workitemkit.RecordHistoryChange, syncAudit *workitemkit.CrossSpaceStatusAudit) error {
	principal, err := workItemPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return AppendWorkItemProjectEventWithChangesTx(ctx, tx, w.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data, changes, syncAudit)
}

// WorkItemServiceForTest composes the extracted workitem domain alongside a
// Store test fixture, attaching repo's notification and cross-space event hooks.
func WorkItemServiceForTest(repo *Store) *workitemfixture.Service {
	if repo.workItemWriter.AttachmentClaims == nil || repo.workItemWriter.Links == nil {
		mergeWorkItemWriter(&repo.workItemWriter, workitemfixture.DomainWriter())
	}
	recordFlowWriter := repo.recordFlowWriter
	if recordFlowWriter == nil {
		recordFlowWriter = definitionfixture.RecordFlowWriter()
	}
	reviewWriter := repo.reviewWriter
	if reviewWriter.ClosedIssueSources == nil {
		reviewWriter = reviewfixture.DomainWriter()
	}
	svc := workitemfixture.New(
		repo.db,
		workitemfixture.WithRecordFlowWriter(recordFlowWriter),
		workitemfixture.WithReviewWriter(reviewWriter),
		workitemfixture.WithCrossSpaceHooks(repo.CrossSpaceHooks()),
		workitemfixture.WithPlanningHooks(WorkItemPlanningHooks(repo)),
		workitemfixture.WithProjectEvents(workItemTestEventWriter{repo: repo}),
		workitemfixture.WithLinkCollaborators(WorkItemLinkCollaborators(repo)),
		workitemfixture.WithRecordCommandEngine(WorkItemCommandEngine(repo)),
	)
	repo.BindWorkItemPipeline(svc.Pipeline())
	return svc
}

// WorkItemActorForTest converts a Store test Principal into a workitemfixture.Actor.
func WorkItemActorForTest(principal Principal) workitemfixture.Actor {
	bearer, _ := principal.InstallationBearer()
	return workitemfixture.ActorFromCredentials(
		principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID, principal.RequestID, bearer,
	)
}

func workItemPrincipalForTest(actor workitemkit.Actor) (Principal, error) {
	if actor.IsSystem() {
		return Principal{TenantID: actor.SystemTenantID, RequestID: actor.RequestID}, nil
	}
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.IsApplication() {
		if actor.Bearer != (authz.InstallationBearer{}) {
			var err error
			principal, err = PrincipalFromInstallationBearer(actor.Bearer)
			if err != nil {
				return Principal{}, err
			}
			principal.RequestID = actor.RequestID
		} else {
			principal.AppID = actor.Subject.ApplicationID()
			principal.InstallationID = actor.Subject.InstallationID()
		}
	}
	return principal, nil
}
