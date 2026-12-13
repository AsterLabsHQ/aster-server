package data

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace/snapshot"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewCrossSpaceService assembles the cross-space domain with workspace policy
// and supplies the work-item writer and review gate reader used by workers.
func NewCrossSpaceService(db *sql.DB) *crossspace.Service {
	return NewCrossSpaceRepo(platformdb.NewTxManager(db), workitembiz.NewCreationUsecase())
}

// NewCrossSpaceRepo uses a pipeline without cross-space hooks so synchronized
// edits cannot enqueue another copy of the same synchronization.
func NewCrossSpaceRepo(tx *platformdb.TxManager, creation *workitembiz.CreationUsecase) *crossspace.Service {
	hooks := crossspacetx.Hooks{}
	workItems := composeWorkItemService(tx, hooks, newEmbeddedPlanningService(tx, hooks), creation, nil)
	reviews := review.Writer()
	notifications := notification.Writer()
	searches := searchdata.Writer()
	flows := definition.RecordFlowWriter()
	workItemWriter := workItems.Writer()
	collaborators := crossspacetx.Collaborators{
		WithNotificationWriter: func(ctx context.Context) context.Context {
			ctx = notificationtx.WithWriter(ctx, notifications)
			ctx = searchtx.WithWriter(ctx, searches)
			ctx = reviewtx.WithWriter(ctx, reviews)
			ctx = definitiontx.WithProjectRecordFlowWriter(ctx, flows)
			return workitemtx.WithWriter(ctx, workItemWriter)
		},
	}
	events := newProjectEvents(crossspacetx.Hooks{})
	appendEvent := func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType string, resource workitemmodel.ProjectEventResource, data any) error {
		subject, bearer, err := actor.Credentials()
		if err != nil {
			return err
		}
		return events.AppendProjectEvent(ctx, tx, workitemmodel.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID},
			projectID, eventType, resource, data)
	}
	collaborators.Relations = definition.CrossSpaceRelationAccess()
	collaborators.Relations.AppendEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error {
		return appendEvent(ctx, tx, actor, projectID, eventType, workitemmodel.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
	}
	collaborators.Sync = definition.CrossSpaceSyncCatalogs()
	bindings := definition.CrossSpaceBindingAccess()
	bindings.NormalizeDraftValues = workitembiz.NormalizeCrossSpaceCandidateDraftValues
	bindings.PrepareDraftForm = func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, typeID string) (crossspacemodel.DraftCandidateForm, error) {
		return workitemdata.PrepareCrossSpaceDraftCandidateForm(ctx, tx, actor, projectID, typeID, crossspace.CandidateScopesMatchTx)
	}
	bindings.AppendBindingEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string, revision int64) error {
		return appendEvent(ctx, tx, actor, projectID, "project.cross_space_field_bindings_updated",
			workitemmodel.ProjectEventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: revision}, map[string]int64{"revision": revision})
	}
	collaborators.Bindings = bindings
	collaborators.LinkRead = workItems.CrossSpaceLinkReadAccess(crossspace.CandidateScopesMatchTx)
	collaborators.LinkWrite = workItems.CrossSpaceLinkWriteAccess()
	collaborators.LinkWrite.AppendLinkEvent = func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType, linkID string, data crossspacemodel.LinkEvent) error {
		return appendEvent(ctx, tx, actor, projectID, eventType, workitemmodel.ProjectEventResource{Type: "cross_space_link", ID: linkID}, data)
	}
	collaborators.Worker = workItems.CrossSpaceWorkerCollaborators()
	collaborators.LoadClosedReviewGate = func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (crossspacemodel.ReviewGate, error) {
		gate, err := reviews.LoadClosedReviewGate(ctx, tx, tenantID, projectID, issueRecordID)
		return crossspacemodel.ReviewGate(gate), err
	}
	collaborators.CaptureEventAuthorizations = snapshot.CaptureAuthorizations
	return crossspace.NewService(tx.DB(), collaborators)
}
