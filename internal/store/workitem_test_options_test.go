package store

import (
	"context"
	"database/sql"
	"sync"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/planningfixture"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

var testNotificationIntentReaders sync.Map

// Test-only transport aliases for deleted store workitem shells, allowing
// existing integration tests in package store_test to keep calling fixtures.
type (
	WorkItemBatchItem                   = workitemkit.WorkItemBatchItem
	WorkItemBatchResult                 = workitemkit.WorkItemBatchResult
	RecordBatchUpdatePreviewItem        = workitemkit.RecordBatchUpdatePreviewItem
	RecordBatchUpdatePreview            = workitemkit.RecordBatchUpdatePreview
	RecordBatchTransitionItem           = workitemkit.RecordBatchTransitionItem
	RecordBatchTransitionInput          = workitemkit.RecordBatchTransitionInput
	RecordBatchLifecycleInput           = workitemkit.RecordBatchLifecycleInput
	RecordBatchLifecyclePreviewItem     = workitemkit.RecordBatchLifecyclePreviewItem
	RecordBatchLifecyclePreview         = workitemkit.RecordBatchLifecyclePreview
	RecordBatchLifecycleResult          = workitemkit.RecordBatchLifecycleResult
	RecordBatchNodeActionItem           = workitemkit.RecordBatchNodeActionItem
	RecordBatchNodeActionInput          = workitemkit.RecordBatchNodeActionInput
	RecordNodeIntentReceipt             = workitemkit.RecordNodeIntentReceipt
	SetRecordNodeAssigneesInput         = workitemkit.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationNodeMapping  = workitemkit.RecordWorkflowMigrationNodeMapping
	RecordWorkflowMigrationRoleMapping  = workitemkit.RecordWorkflowMigrationRoleMapping
	RecordWorkflowMigrationRecordInput  = workitemkit.RecordWorkflowMigrationRecordInput
	RecordWorkflowMigrationGroupMapping = workitemkit.RecordWorkflowMigrationGroupMapping
	RecordWorkflowMigrationInput        = workitemkit.RecordWorkflowMigrationInput
	RecordWorkflowMigrationOption       = workitemkit.RecordWorkflowMigrationOption
	RecordWorkflowMigrationRoleChange   = workitemkit.RecordWorkflowMigrationRoleChange
	RecordWorkflowMigrationItem         = workitemkit.RecordWorkflowMigrationItem
	RecordWorkflowMigrationGroup        = workitemkit.RecordWorkflowMigrationGroup
	RecordWorkflowMigrationPreview      = workitemkit.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult       struct {
		Items    []Record                         `json:"items"`
		Outcomes []RecordWorkflowMigrationOutcome `json:"outcomes,omitempty"`
	}
	ProjectRecordSchema        = workitemkit.ProjectRecordSchema
	RecordSchemaType           = workitemkit.RecordSchemaType
	RecordSchemaWorkflow       = workitemkit.RecordSchemaWorkflow
	RecordRoleAppearanceOption = workitemkit.RecordRoleAppearanceOption
	RecordHistoryActor         = workitemkit.RecordHistoryActor
	RecordHistoryEntry         = workitemkit.RecordHistoryEntry
	RecordHistoryPage          = workitemkit.RecordHistoryPage
	RecordExportResult         struct {
		CSV         []byte
		Content     []byte
		ContentType string
		Filename    string
		Count       int
	}
	UpdateWorkItemInput struct {
		UpdateRecordInput
		Revision WorkItemRevision `json:"revision"`
	}
)

const MaxRelatedViewAttachTargets = workitemfixture.MaxRelatedViewAttachTargets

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

func (w workItemTestEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any, changes []workitemkit.RecordHistoryChange, syncAudit workitemkit.CrossSpaceEventAudit) error {
	principal, err := workItemPrincipalForTest(actor)
	if err != nil {
		return err
	}
	return AppendWorkItemProjectEventWithChangesTx(ctx, tx, w.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data, changes, syncAudit)
}

func mapWorkItemTestError(err error) error {
	if err == nil {
		return nil
	}
	mapped := errs.MapHTTP(err)
	if !mapped.Internal && mapped.Code != "" {
		return &Error{Status: mapped.Status, Code: mapped.Code, Message: mapped.Message}
	}
	return err
}

// WorkItemServiceForTest composes the extracted workitem domain alongside a
// Store test fixture, attaching repo's notification and cross-space event hooks.
func WorkItemServiceForTest(repo *Store) *workitemfixture.Service {
	return workItemServiceForTestWithPlanning(repo, nil)
}

func workItemServiceForTestWithPlanning(repo *Store, planningSvc *planningfixture.Service) *workitemfixture.Service {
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
	if planningSvc == nil {
		planningSvc = newBarePlanningServiceForTest(repo)
	}
	linkCollabs := WorkItemLinkCollaborators(repo)
	linkCollabs.RequireDeliverableLinkPublication = planningSvc.RequireDeliverableLinkPublication
	opts := []workitemfixture.Option{
		workitemfixture.WithRecordFlowWriter(recordFlowWriter),
		workitemfixture.WithReviewWriter(reviewWriter),
		workitemfixture.WithCrossSpaceHooks(repo.CrossSpaceHooks()),
		workitemfixture.WithPlanningHooks(planningSvc.WorkItemPlanningHooks()),
		workitemfixture.WithProjectEvents(workItemTestEventWriter{repo: repo}),
		workitemfixture.WithLinkCollaborators(linkCollabs),
		workitemfixture.WithNotificationWriter(notificationfixture.Writer()),
	}
	if raw, ok := testNotificationIntentReaders.Load(repo); ok {
		opts = append(opts, workitemfixture.WithNotificationIntentReader(raw.(workitemkit.NotificationIntentReader)))
	}
	svc := workitemfixture.New(repo.db, opts...)
	planningSvc.BindWorkItemWriter(svc.Writer())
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
