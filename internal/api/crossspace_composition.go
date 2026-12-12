package api

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/reviewcontract"
	"ones.local/backend/internal/contracts/searchcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	kernelevents "ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewCrossSpaceService assembles the cross-space domain with workspace policy
// and wires cross-space worker writes directly to domain/workitem and
// closed-review gate reads directly to domain/review.
func NewCrossSpaceService(db *sql.DB) *crossspace.Service {
	workItems := newWorkItemPipelineService(platformdb.NewTxManager(db), crossspacecontract.Hooks{})
	reviews := review.Writer()
	notifications := notification.Writer()
	searches := domainsearch.Writer()
	flows := definition.RecordFlowWriter()
	workItemWriter := workItems.Writer()
	collaborators := crossspacecontract.Collaborators{
		WithNotificationWriter: func(ctx context.Context) context.Context {
			ctx = notificationcontract.WithWriter(ctx, notifications)
			ctx = searchcontract.WithWriter(ctx, searches)
			ctx = reviewcontract.WithWriter(ctx, reviews)
			ctx = definitioncontract.WithProjectRecordFlowWriter(ctx, flows)
			return workitemcontract.WithWriter(ctx, workItemWriter)
		},
	}
	events := newProjectEvents(crossspacecontract.Hooks{})
	appendEvent := func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, projectID, eventType string, resource workitemcontract.ProjectEventResource, data any) error {
		subject, bearer, err := actor.Credentials()
		if err != nil {
			return err
		}
		return events.AppendProjectEvent(ctx, tx, workitemcontract.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID},
			projectID, eventType, resource, data)
	}
	collaborators.Relations = definition.CrossSpaceRelationAccess()
	collaborators.Relations.AppendEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error {
		return appendEvent(ctx, tx, actor, projectID, eventType, workitemcontract.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
	}
	collaborators.Sync = definition.CrossSpaceSyncCatalogs()
	bindings := definition.CrossSpaceBindingAccess()
	bindings.NormalizeDraftValues = domainworkitem.NormalizeCrossSpaceCandidateDraftValues
	bindings.PrepareDraftForm = func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, projectID, typeID string) (crossspacecontract.DraftCandidateForm, error) {
		return domainworkitem.PrepareCrossSpaceDraftCandidateForm(ctx, tx, actor, projectID, typeID, crossspace.CandidateScopesMatchTx)
	}
	bindings.AppendBindingEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, projectID string, revision int64) error {
		return appendEvent(ctx, tx, actor, projectID, "project.cross_space_field_bindings_updated",
			workitemcontract.ProjectEventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: revision}, map[string]int64{"revision": revision})
	}
	collaborators.Bindings = bindings
	collaborators.LinkRead = workItems.CrossSpaceLinkReadAccess(crossspace.CandidateScopesMatchTx)
	collaborators.LinkWrite = workItems.CrossSpaceLinkWriteAccess()
	collaborators.LinkWrite.AppendLinkEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, projectID, eventType, linkID string, data crossspacecontract.LinkEvent) error {
		return appendEvent(ctx, tx, actor, projectID, eventType, workitemcontract.ProjectEventResource{Type: "cross_space_link", ID: linkID}, data)
	}
	collaborators.Worker = workItems.CrossSpaceWorkerCollaborators()
	collaborators.LoadClosedReviewGate = func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (crossspacecontract.ReviewGate, error) {
		gate, err := reviews.LoadClosedReviewGate(ctx, tx, tenantID, projectID, issueRecordID)
		return crossspacecontract.ReviewGate(gate), err
	}
	collaborators.CaptureEventAuthorizations = func(ctx context.Context, tx *sql.Tx, tenantID, eventID string, payload json.RawMessage) error {
		_, err := tx.ExecContext(ctx, kernelevents.CaptureEventAuthorizationsSQL, tenantID, eventID, string(payload))
		return err
	}
	return crossspace.NewService(db, collaborators)
}
