package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/workitemkit"
)

var (
	errMissingWorkItemAttachmentClaimWriter = errors.New("workitem attachment claim writer is required")
	errMissingWorkItemLinkWriter            = errors.New("workitem link writer is required")
	errMissingWorkItemRecordCommandWriter   = errors.New("workitem record command writer is required")
	errMissingWorkItemIdempotencyWriter     = errors.New("workitem idempotency receipt writer is required")
	errMissingWorkItemAssignmentWriter      = errors.New("workitem record assignment writer is required")
	errMissingWorkItemRecordNodeWriter      = errors.New("workitem record node writer is required")
	errMissingWorkItemNodeIntentWriter      = errors.New("workitem record node intent writer is required")
	errMissingWorkItemMigrationWriter       = errors.New("workitem record workflow migration writer is required")
	errMissingWorkItemRecordPipeline        = errors.New("workitem record pipeline is required")
	defaultTestWorkItemWriter               workitemkit.Writer
	defaultTestWorkItemPipelineFactory      func(*Store) workitemkit.RecordPipeline
)

// WithWorkItemWriter injects transaction-bound workitem write contracts owned
// by the workitem domain into legacy Store write transactions.
func WithWorkItemWriter(writer workitemkit.Writer) StoreOption {
	return func(s *Store) { s.workItemWriter = writer }
}

// BindWorkItemPipeline attaches the domain/workitem transactional RecordPipeline
// to this Store so unextracted planning, review collaborators, and Phase-2 node
// paths call forward into internal/domain/workitem.
func (s *Store) BindWorkItemPipeline(pipeline workitemkit.RecordPipeline) {
	if s != nil && pipeline != nil {
		s.workItemWriter.RecordPipeline = pipeline
	}
}

// CrossSpaceHooks returns the cross-space hooks configured on this Store.
func (s *Store) CrossSpaceHooks() crossspacekit.Hooks {
	if s == nil {
		return crossspacekit.Hooks{}
	}
	return s.crossSpaceHooks
}

func mergeWorkItemWriter(dst *workitemkit.Writer, src workitemkit.Writer) {
	if src.AttachmentClaims != nil {
		dst.AttachmentClaims = src.AttachmentClaims
	}
	if src.RoleDefaultBindings != nil {
		dst.RoleDefaultBindings = src.RoleDefaultBindings
	}
	if src.Links != nil {
		dst.Links = src.Links
	}
	if src.RecordCommands != nil {
		dst.RecordCommands = src.RecordCommands
	}
	if src.RecordLifecycle != nil {
		dst.RecordLifecycle = src.RecordLifecycle
	}
	if src.RecordNumbering != nil {
		dst.RecordNumbering = src.RecordNumbering
	}
	if src.IdempotencyReceipts != nil {
		dst.IdempotencyReceipts = src.IdempotencyReceipts
	}
	if src.RecordAssignments != nil {
		dst.RecordAssignments = src.RecordAssignments
	}
	if src.RecordNodes != nil {
		dst.RecordNodes = src.RecordNodes
	}
	if src.RecordNodeIntents != nil {
		dst.RecordNodeIntents = src.RecordNodeIntents
	}
	if src.RecordWorkflowMigrations != nil {
		dst.RecordWorkflowMigrations = src.RecordWorkflowMigrations
	}
	if src.RecordPipeline != nil {
		dst.RecordPipeline = src.RecordPipeline
	}
}

func (s *Store) withWorkItemWriter(ctx context.Context) context.Context {
	writer := defaultTestWorkItemWriter
	mergeWorkItemWriter(&writer, workitemkit.WriterFrom(ctx))
	if s != nil {
		mergeWorkItemWriter(&writer, s.workItemWriter)
		if writer.RecordPipeline == nil && defaultTestWorkItemPipelineFactory != nil {
			writer.RecordPipeline = defaultTestWorkItemPipelineFactory(s)
		}
	}
	return workitemkit.WithWriter(ctx, writer)
}

func attachmentClaimWriterFrom(ctx context.Context) (workitemkit.AttachmentClaimWriter, error) {
	writer := workitemkit.WriterFrom(ctx).AttachmentClaims
	if writer == nil {
		writer = defaultTestWorkItemWriter.AttachmentClaims
	}
	if writer == nil {
		return nil, errMissingWorkItemAttachmentClaimWriter
	}
	return writer, nil
}

func linkWriterFrom(ctx context.Context) (workitemkit.LinkWriter, error) {
	writer := workitemkit.WriterFrom(ctx).Links
	if writer == nil {
		writer = defaultTestWorkItemWriter.Links
	}
	if writer == nil {
		return nil, errMissingWorkItemLinkWriter
	}
	return writer, nil
}

// workItemWriterFrom resolves one workitem write contract from the ctx writer,
// then the test default, and reports missing explicitly.
func workItemWriterFrom[T comparable](ctx context.Context, pick func(workitemkit.Writer) T, missing error) (T, error) {
	var zero T
	writer := pick(workitemkit.WriterFrom(ctx))
	if writer == zero {
		writer = pick(defaultTestWorkItemWriter)
	}
	if writer == zero {
		return zero, missing
	}
	return writer, nil
}

func recordCommandWriterFrom(ctx context.Context) (workitemkit.RecordCommandWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordCommandWriter { return w.RecordCommands }, errMissingWorkItemRecordCommandWriter)
}

func idempotencyReceiptWriterFrom(ctx context.Context) (workitemkit.IdempotencyReceiptWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.IdempotencyReceiptWriter { return w.IdempotencyReceipts }, errMissingWorkItemIdempotencyWriter)
}

func recordAssignmentWriterFrom(ctx context.Context) (workitemkit.RecordAssignmentWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordAssignmentWriter { return w.RecordAssignments }, errMissingWorkItemAssignmentWriter)
}

func recordNodeWriterFrom(ctx context.Context) (workitemkit.RecordNodeWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNodeWriter { return w.RecordNodes }, errMissingWorkItemRecordNodeWriter)
}

func recordNodeIntentWriterFrom(ctx context.Context) (workitemkit.RecordNodeIntentWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNodeIntentWriter { return w.RecordNodeIntents }, errMissingWorkItemNodeIntentWriter)
}

func recordWorkflowMigrationWriterFrom(ctx context.Context) (workitemkit.RecordWorkflowMigrationWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordWorkflowMigrationWriter {
		return w.RecordWorkflowMigrations
	}, errMissingWorkItemMigrationWriter)
}

func recordPipelineFrom(ctx context.Context) (workitemkit.RecordPipeline, error) {
	pipeline := workitemkit.WriterFrom(ctx).RecordPipeline
	if pipeline == nil {
		pipeline = defaultTestWorkItemWriter.RecordPipeline
	}
	if pipeline == nil {
		return nil, errMissingWorkItemRecordPipeline
	}
	return pipeline, nil
}

func workItemActorFromPrincipal(principal Principal) (workitemkit.Actor, error) {
	if principal.MemberID == "" && principal.InstallationID == "" && principal.AppID == "" && principal.TenantID != "" {
		return workitemkit.Actor{SystemTenantID: principal.TenantID, RequestID: principal.RequestID}, nil
	}
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		return workitemkit.Actor{}, err
	}
	actor := workitemkit.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		if bearer, err := principal.InstallationBearer(); err == nil {
			actor.Bearer = bearer
		}
	}
	return actor, nil
}

func workItemAccessFromRecordAccess(access recordAccess) (workitemkit.AccessContext, error) {
	actor, err := workItemActorFromPrincipal(access.actor)
	if err != nil {
		return workitemkit.AccessContext{}, err
	}
	return workitemkit.AccessContext{
		Actor:         actor,
		ProjectID:     access.projectID,
		Admin:         access.admin,
		ProjectEditor: access.projectEditor,
		Writing:       access.writing,
	}, nil
}

func principalFromWorkItemActor(actor workitemkit.Actor) (Principal, error) {
	if actor.IsSystem() {
		return Principal{TenantID: actor.SystemTenantID, RequestID: actor.RequestID}, nil
	}
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		if actor.Bearer != (authz.InstallationBearer{}) {
			var err error
			principal, err = PrincipalFromInstallationBearer(actor.Bearer)
			if err != nil {
				return Principal{}, invalidApplicationToken()
			}
			principal.RequestID = actor.RequestID
		} else {
			principal.AppID = actor.Subject.ApplicationID()
			principal.InstallationID = actor.Subject.InstallationID()
		}
	}
	return principal, nil
}

type workItemCrossSpaceAuditAdapter struct {
	audit *workitemkit.CrossSpaceStatusAudit
}

func (a workItemCrossSpaceAuditAdapter) syncJobID() string { return a.audit.JobID }

func (a workItemCrossSpaceAuditAdapter) matches(tx *sql.Tx, actor Principal, projectID, eventType string, resource eventResource,
	data any, changes []RecordHistoryChange, cause automationCause,
) bool {
	audit := a.audit
	if tx == nil || audit.Tx != tx || audit.JobID == "" || audit.TenantID == "" || !crossSpaceStatusSystemActor(actor, audit.TenantID) ||
		cause.ProjectID != audit.CauseProjectID || cause.RunID != audit.CauseRunID ||
		audit.ProjectID != projectID || resource.Type != "work_item" || resource.ID != audit.RecordID ||
		resource.Revision != audit.RecordRevision || resource.Revision < 1 || len(changes) != 0 {
		return false
	}
	switch eventType {
	case "work_item.status_changed":
		edge, ok := data.(map[string]any)
		return ok && len(edge) == 2 && edge["previousStatus"] == audit.FromStatus && edge["status"] == audit.ToStatus
	case "work_item.archived":
		archive, ok := data.(map[string]time.Time)
		return ok && len(archive) == 1 && !audit.ArchivedAt.IsZero() && archive["archivedAt"].Equal(audit.ArchivedAt)
	default:
		return false
	}
}

// AppendWorkItemProjectEventTx appends a project-scoped audit and outbox event
// (plus follower / mention notification fan-out) inside the caller's write
// transaction until eventkit owns project events.
func AppendWorkItemProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	return AppendWorkItemProjectEventWithChangesTx(ctx, tx, repo, actor, projectID, eventType, resourceType, resourceID, revision, data, nil, nil)
}

// AppendWorkItemProjectEventWithChangesTx appends a project-scoped audit and
// outbox event with structured field history changes and optional cross-space
// status sync audit attribution.
func AppendWorkItemProjectEventWithChangesTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any, changes []RecordHistoryChange, syncAudit *workitemkit.CrossSpaceStatusAudit) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	var audit crossSpaceEventAudit
	if syncAudit != nil {
		audit = workItemCrossSpaceAuditAdapter{audit: syncAudit}
	}
	return appendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data, changes, audit)
}

// WorkItemPlanningHooks exposes ONLY the 5 narrow cross-domain write hooks
// pointing to unextracted planning tables (tasks, pending cross-project date
// rules, node preset dependencies, deleted-record plan cleanup, and plan
// deliverables / schedule / task templates).
func WorkItemPlanningHooks(repo *Store) workitemkit.PlanningHooks {
	bindCtx := func(ctx context.Context) context.Context {
		if repo != nil {
			return repo.withNotificationWriter(ctx)
		}
		return ctx
	}
	makeAccess := func(tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool) (recordAccess, Principal, error) {
		principal, err := principalFromWorkItemActor(actor)
		if err != nil {
			return recordAccess{}, Principal{}, err
		}
		access := newRecordAccess(tx, principal, projectID)
		access.admin = admin
		access.projectEditor = !admin
		access.writing = writing
		return access, principal, nil
	}
	sourceFromDeliverable := func(source workitemkit.DeliverableSource) recordCreation {
		var flow *recordFlowSnapshot
		if source.NodeFlow != nil {
			flow = &recordFlowSnapshot{NodeFlow: source.NodeFlow}
		}
		return recordCreation{
			Record:            storeRecordFromWorkItem(source.Record),
			isTask:            source.IsTask,
			configRevision:    source.ConfigRevision,
			flow:              flow,
			taskDeliverables:  source.TaskDeliverables,
			deliverableBudget: source.DeliverableBudget,
		}
	}
	return workitemkit.PlanningHooks{
		InsertTaskOnCreate: workitemkit.TaskOnCreateHooks{
			ValidateTaskOwnerNode: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, parent workitemkit.Record, ownerNodeID string, requireExistingParent bool) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return validateRecordTaskOwnerNode(ctx, access, storeRecordFromWorkItem(parent), ownerNodeID, requireExistingParent)
			},
			InsertTask: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, task workitemkit.Record, ownerID, ownerNodeID string, baseDurationWorkdays *int) error {
				ctx = bindCtx(ctx)
				access, principal, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO tasks
					(tenant_id, project_id, id, owner_id, base_duration_workdays)
					VALUES ($1, $2, $3::uuid, $4::uuid, $5)`,
					principal.TenantID, projectID, task.ID,
					sql.NullString{String: ownerID, Valid: ownerID != ""}, baseDurationWorkdays); err != nil {
					return err
				}
				if ownerNodeID != "" {
					return saveRecordTaskNodeBinding(ctx, access, ownerID, storeRecordFromWorkItem(task), ownerNodeID)
				}
				return nil
			},
			AppendTaskNodeChanged: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, ownerID string, task workitemkit.Record, previousNodeID, nodeID string) error {
				ctx = bindCtx(ctx)
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return err
				}
				return appendRecordTaskNodeChanged(ctx, tx, principal, projectID, ownerID, storeRecordFromWorkItem(task), previousNodeID, nodeID)
			},
		},
		RecordPendingDateRuleOnCreate: workitemkit.PendingDateRuleOnCreateHooks{
			Plan: func(ctx context.Context, actor workitemkit.Actor, projectID string, input workitemkit.CreateWorkItemInput, key string) workitemkit.DateRulePlan {
				if repo == nil {
					return createRecordDateRulePlan{}
				}
				ctx = bindCtx(ctx)
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return createRecordDateRulePlan{}
				}
				return repo.planCreateRecordDateRules(ctx, principal, projectID, createRecordInputFromWorkItem(input), key)
			},
			LockMemberAccount: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor) error {
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return err
				}
				return lockCreateRecordDateRuleMemberAccount(ctx, tx, principal)
			},
			Apply: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, record workitemkit.Record, nodeFlow *ProjectNodeFlow, plan workitemkit.DateRulePlan, peersLocked bool) (workitemkit.Record, error) {
				if repo == nil {
					return record, nil
				}
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return workitemkit.Record{}, err
				}
				var flow *recordFlowSnapshot
				if nodeFlow != nil {
					flow = &recordFlowSnapshot{NodeFlow: nodeFlow}
				}
				datePlan, _ := plan.(createRecordDateRulePlan)
				storeRec := storeRecordFromWorkItem(record)
				if err := repo.applyCreateRecordDateRules(ctx, access, &storeRec, flow, datePlan, peersLocked); err != nil {
					return workitemkit.Record{}, err
				}
				return workItemRecordFrom(storeRec), nil
			},
		},
		InsertNodePresetDependencies: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, flow ProjectNodeFlow) error {
			return insertRecordNodePresets(ctx, tx, tenantID, projectID, recordID, flow)
		},
		CleanupDeletedRecordPlanData: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM cross_project_node_start_jobs
				WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, tenantID, projectID, recordID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM record_plan_baselines
				WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, tenantID, projectID, recordID)
			return err
		},
		PlanDeliverableAndSchedule: workitemkit.PlanDeliverableAndScheduleHooks{
			NormalizeCreateTaskTemplate: func(actor workitemkit.Actor, selection *CreateRecordTaskTemplateInput) (*CreateRecordTaskTemplateInput, error) {
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return nil, err
				}
				return normalizeCreateRecordTaskTemplate(principal, selection)
			},
			SelectCreateTaskTemplate: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemkit.Record, selection *CreateRecordTaskTemplateInput) (workitemkit.SelectedTaskTemplate, error) {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return workitemkit.SelectedTaskTemplate{}, err
				}
				tmpl, err := selectCreateRecordTaskTemplate(ctx, access, configRevision, storeRecordFromWorkItem(parent), selection)
				if err != nil || tmpl == nil {
					return workitemkit.SelectedTaskTemplate{}, err
				}
				holdsInitial := false
				if parent.HasNodeFlow {
					holdsInitial = len(tmpl.NodeDependencies) != 0
				}
				var selectorFieldID string
				if tmpl.CreateCondition != nil {
					selectorFieldID = tmpl.CreateCondition.FieldID
				}
				return workitemkit.SelectedTaskTemplate{
					Template:         *tmpl,
					HoldsInitialNode: holdsInitial,
					SelectorFieldID:  selectorFieldID,
				}, nil
			},
			ApplyCreateTaskTemplate: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemkit.Record, selected workitemkit.SelectedTaskTemplate, options *CreateRecordTaskTemplateInput) (*workitemkit.CreatedTaskTemplateApplication, error) {
				tmpl, ok := selected.Template.(TaskTemplate)
				if !ok {
					return nil, nil
				}
				ctx = bindCtx(ctx)
				access, principal, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return nil, err
				}
				var receipt *CreatedTaskTemplateApplication
				if repo != nil {
					receipt, err = repo.applyCreateRecordTaskTemplate(ctx, tx, access, principal, projectID, configRevision, storeRecordFromWorkItem(parent), tmpl, options)
				} else {
					receipt, err = (&Store{}).applyCreateRecordTaskTemplate(ctx, tx, access, principal, projectID, configRevision, storeRecordFromWorkItem(parent), tmpl, options)
				}
				return (*workitemkit.CreatedTaskTemplateApplication)(receipt), err
			},
			CheckTaskTemplateReplayNodeAccess: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, parentID, templateID string, requireUpdate bool) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return checkTaskTemplateReplayNodeAccess(ctx, access, parentID, templateID, requireUpdate)
			},
			GenerateDeliverables: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, source workitemkit.DeliverableSource) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return generateRecordPlanDeliverables(ctx, access, sourceFromDeliverable(source))
			},
			ValidateAutomationDeliverables: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, source workitemkit.DeliverableSource) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				remaining := source.DeliverableBudget
				if remaining == nil {
					budget := maxGeneratedPlanDeliverables
					remaining = &budget
				}
				return validateAutomationPlanDeliverables(ctx, access, sourceFromDeliverable(source), remaining)
			},
			RequirePlanDeliverablesCompleted: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitemkit.Record, nodeID string, taskDeliverables *ProjectPlanDeliverables) error {
				return requirePlanDeliverablesCompleted(ctx, tx, tenantID, projectID, storeRecordFromWorkItem(record), nodeID, taskDeliverables)
			},
			CheckTaskPlanDeliverablesCompleted: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemkit.Record, collectCause bool) (workitemkit.AutomationCause, error) {
				cause, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, storeRecordFromWorkItem(before), nil, collectCause)
				return workitemkit.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			RequireDeliverableFieldPublication: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, configRevision int64, before workitemkit.Record, changedIDs []string) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return requireDeliverableFieldPublication(ctx, access, configRevision, storeRecordFromWorkItem(before), changedIDs)
			},
			RequireRecordSchedulePublication: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, before workitemkit.Record) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return requireRecordSchedulePublication(ctx, access, storeRecordFromWorkItem(before))
			},
			ValidateRecordMilestoneTaskDue: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, before workitemkit.Record, due string) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return validateRecordMilestoneTaskDue(ctx, access, storeRecordFromWorkItem(before), due)
			},
			CheckRecordTransitionPredecessors: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemkit.Record, targetStatus string, collectCause bool) (workitemkit.AutomationCause, error) {
				cause, err := checkRecordTransitionPredecessors(ctx, tx, tenantID, projectID, storeRecordFromWorkItem(before), targetStatus, collectCause)
				return workitemkit.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			RecoverTrimmedReviewElement: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin, writing bool, deliverableID string) error {
				ctx = bindCtx(ctx)
				access, _, err := makeAccess(tx, actor, projectID, admin, writing)
				if err != nil {
					return err
				}
				return access.recoverTrimmedRecordReviewElement(ctx, deliverableID)
			},
			WakePlanNodeStartsForCompletedTask: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, before, after workitemkit.Record, collectCause, internal bool) error {
				ctx = bindCtx(ctx)
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return err
				}
				return wakePlanNodeStartsForCompletedTask(ctx, tx, principal, projectID, storeRecordFromWorkItem(before), storeRecordFromWorkItem(after), nodeStartEvidence{
					collectCause: collectCause, internal: internal,
				})
			},
			ReconcileDeliverableAutomaticNodes: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, seeds ...string) ([]string, error) {
				ctx = bindCtx(ctx)
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return nil, err
				}
				changed, err := reconcileDeliverableAutomaticNodes(ctx, tx, principal, projectID, seeds...)
				if err != nil || len(changed) == 0 {
					return nil, err
				}
				return slices.Sorted(maps.Keys(changed)), nil
			},
			ReconcileDeliverableNodesWithCauseEvidence: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, inheritedRecordID string, inheritedCause workitemkit.AutomationCause, collectPrerequisiteCauses bool, seeds ...string) ([]string, error) {
				ctx = bindCtx(ctx)
				principal, err := principalFromWorkItemActor(actor)
				if err != nil {
					return nil, err
				}
				evidence := deliverableCauseEvidence{collectPrerequisiteCauses: collectPrerequisiteCauses}
				if inheritedRecordID != "" {
					evidence.inherited = completedRecordCause{
						tx: tx, tenantID: principal.TenantID, projectID: projectID, recordID: inheritedRecordID,
						cause: automationCause{ProjectID: inheritedCause.ProjectID, RunID: inheritedCause.RunID},
					}
				}
				changed, err := reconcileDeliverableNodesWithCauseEvidence(ctx, tx, principal, projectID, evidence, seeds...)
				if err != nil || len(changed) == 0 {
					return nil, err
				}
				return slices.Sorted(maps.Keys(changed)), nil
			},
		},
	}
}

// WorkItemLinkCollaborators exposes narrow transaction-bound hooks into
// unextracted plan deliverable publication checks and detail-tree queries.
func WorkItemLinkCollaborators(repo *Store) workitemkit.LinkCollaborators {
	return workitemkit.LinkCollaborators{
		RequireDeliverableLinkPublication: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin bool, configRevision int64, link workitemkit.Link) error {
			if admin {
				return nil
			}
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return err
			}
			access := newRecordAccess(tx, principal, projectID)
			access.admin = admin
			return requireDeliverableLinkPublication(ctx, access, configRevision, link)
		},
		QueryDetailTree: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, input workitemkit.DetailTreeQueryInput) (workitemkit.RecordTreePage, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access, err := loadRecordAccess(ctx, tx, principal, input.ProjectID)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access.admin = input.Admin
			view := SavedView{ID: input.View.ID, ViewInput: relatedTreeViewInput(input.View, input.AnchorTypeID)}
			tree, _, err := projectTreeViewDefinition(&input.Config, view.ViewInput)
			if err != nil {
				return workitemkit.RecordTreePage{}, conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
			}
			digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + input.FormID + "\x00" + string(input.AnchorRevision)))
			viewRevision := ProjectViewReadRevision(hex.EncodeToString(digest[:]))
			page, err := queryRecordTree(ctx, access, tree, view, input.ConfigRevision, viewRevision, input.AnchorID, RecordTreeQuery(input.Query))
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			rows := make([]workitemkit.RecordTreeRow, len(page.Rows))
			for i, row := range page.Rows {
				item := row.Record
				rows[i] = workitemkit.RecordTreeRow{
					Record: workitemkit.WorkItemQuerySnapshot{
						ID:                    item.ID,
						DisplayCode:           item.DisplayCode,
						TypeID:                item.TypeID,
						BusinessLineID:        item.BusinessLineID,
						Title:                 item.Title,
						Status:                item.Status,
						Values:                item.Values,
						AssigneeIDs:           item.AssigneeIDs,
						CreatedAt:             item.CreatedAt,
						CanEdit:               item.CanEdit,
						HasNewWorkflowVersion: item.HasNewWorkflowVersion,
						Revision:              item.WorkItemRevision,
					},
					ProjectID:   row.ProjectID,
					Level:       row.Level,
					ParentID:    row.ParentID,
					ChildCount:  row.ChildCount,
					HasChildren: row.HasChildren,
					Context:     row.Context,
					ChildCursor: row.ChildCursor,
				}
			}
			return workitemkit.RecordTreePage{
				Rows:           rows,
				NextCursor:     page.NextCursor,
				Truncated:      page.Truncated,
				ConfigRevision: page.ConfigRevision,
				ViewRevision:   string(page.ViewRevision),
			}, nil
		},
	}
}
