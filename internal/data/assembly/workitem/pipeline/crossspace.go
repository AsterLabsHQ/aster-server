package pipeline

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace/snapshot"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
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

// NewCrossSpaceRepo uses a pipeline without cross-space hooks so synchronized
// edits cannot enqueue another copy of the same synchronization.
func NewCrossSpaceRepo(tx *platformdb.TxManager, creation *workitembiz.CreationUsecase) *crossspace.Service {
	hooks := crossspacetx.Hooks{}
	reviews := review.Writer()
	workItems := NewWorkItemService(tx, hooks, nil, creation, reviews, FullPlanningHooks(), nil)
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
	appendEvent := crossSpaceEventAppender(events)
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
	bindings.AppendBindingEvent = bindingEventAppender(appendEvent)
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

func NewCrossSpaceHooks(repo *crossspace.Service) crossspacetx.Hooks { return repo.Hooks() }

type crossSpaceAppender func(context.Context, *sql.Tx, crossspacemodel.Actor, string, string, workitemmodel.ProjectEventResource, any) error

func crossSpaceEventAppender(events eventwriter.Writer) crossSpaceAppender {
	return func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType string, resource workitemmodel.ProjectEventResource, data any) error {
		subject, bearer, err := actor.Credentials()
		if err != nil {
			return err
		}
		return events.AppendProjectEvent(ctx, tx, workitemmodel.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID},
			projectID, eventType, resource, data)
	}
}

func bindingEventAppender(appendEvent crossSpaceAppender) func(context.Context, *sql.Tx, crossspacemodel.Actor, string, int64) error {
	return func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string, revision int64) error {
		return appendEvent(ctx, tx, actor, projectID, "project.cross_space_field_bindings_updated",
			workitemmodel.ProjectEventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: revision}, map[string]int64{"revision": revision})
	}
}

// NewBindingCollaborators publishes the same event as the full command pipeline.
func NewBindingCollaborators(service *projectevents.Service) crossspacetx.BindingCollaborators {
	events := eventwriter.NewWriter(crossspacetx.Hooks{}, service)
	return crossspacetx.BindingCollaborators{AppendBindingEvent: bindingEventAppender(crossSpaceEventAppender(events))}
}

func NewBindingHooks(repo *crossspace.Service) crossspacetx.Hooks { return repo.BindingHooks() }
