package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	automationTransitionStatus             = "transition_status"
	automationSetDates                     = "set_dates"
	automationTransitionSourceMismatchCode = "transition_source_mismatch"
)

func automationTransitionSourceMismatch() error {
	return conflict(automationTransitionSourceMismatchCode, "工作项当前状态或已采用的流程与自动化动作不匹配")
}

func automationActionFrom(ctx context.Context, actor workitembiz.Actor) *automationtx.ActionExecution {
	return automationtx.ActionExecutionForActor(ctx, automationContractActor(actor))
}

func automationCommandMatchesProject(command *automationtx.ActionExecution, tx *sql.Tx, actor workitembiz.Actor, projectID string) bool {
	return command.MatchesProject(tx, automationContractActor(actor), projectID)
}

func automationProjectAccess(ctx context.Context, execution *automationtx.InstallationExecution, tx *sql.Tx, actor workitembiz.Actor, projectID, scope string) (int64, error) {
	if !execution.MatchesProject(tx, automationContractActor(actor), projectID) ||
		(scope != "" && scope != applicationScopeWorkItemsRead && scope != applicationScopeWorkItemsWrite) {
		return 0, automationmodel.AuthorityUnavailable()
	}
	grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, actor.TenantID(), projectID, actor.InstallationID(), automationmodel.ExecutorScopes(), execution.AuthorizationID, false)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && grant.ApplicationID != actor.ApplicationID()) {
		return 0, automationmodel.AuthorityUnavailable()
	}
	if command := automationActionFrom(ctx, actor); err == nil && command != nil && command.Action.Kind == automationmodel.AutomationSetAssignees {
		if !automationmodel.AssignmentAuthorized(execution.AssignmentGeneration, grant.AssignmentGeneration) ||
			grant.ProjectRevision != execution.ProjectRevision {
			return 0, automationmodel.AssignmentForbidden()
		}
	}
	return grant.ProjectRevision, err
}

func requireAutomationAction(access recordAccess, source workitembiz.Record, kind string, dryRun bool, ctx context.Context) (*automationtx.ActionExecution, error) {
	command := automationActionFrom(ctx, access.actor)
	if command == nil || !automationCommandMatchesProject(command, access.tx, access.actor, access.projectID) ||
		command.DryRun != dryRun || command.Action.Kind != kind || source.ID != command.SourceID ||
		source.Revision != command.SourceRevision || source.TypeID != command.Execution.SourceTypeID ||
		access.admin || access.projectEditor {
		return nil, automationmodel.AuthorityUnavailable()
	}
	return command, nil
}

func requireAutomationFieldUpdate(ctx context.Context, access recordAccess, source workitembiz.Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, source, "set_fields", dryRun, ctx)
	if err != nil {
		return err
	}
	if input.sharedProjectLock != (!dryRun && command.Execution.SharedProject) {
		return automationmodel.AuthorityUnavailable()
	}
	input.sharedProjectLock = false
	input.generatedValues = false
	input.previewOverlay = nil
	expected, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{Revision: source.Revision, Values: command.Action.Values})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func mergedAutomationSchedule(before *Schedule, action automationmodel.AutomationAction) *Schedule {
	var next Schedule
	if before != nil {
		next = *before
	}
	if action.StartDate != nil {
		next.StartDate = *action.StartDate
	}
	if action.DueDate != nil {
		next.DueDate = *action.DueDate
	}
	// Return a non-nil empty schedule so normalizeRecordUpdate records scheduleProvided when clearing dates.
	if next.StartDate == "" && next.DueDate == "" && next.EstimateMinutes == nil {
		return &Schedule{}
	}
	return &next
}

func requireAutomationDateUpdate(ctx context.Context, access recordAccess, source workitembiz.Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, source, automationSetDates, dryRun, ctx)
	if err != nil || (!dryRun && !access.writing) {
		return automationmodel.AuthorityUnavailable()
	}
	input.previewOverlay = nil
	expected, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{
		Revision: source.Revision,
		Schedule: mergedAutomationSchedule(source.Schedule, command.Action),
	})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func requireAutomationAssignment(ctx context.Context, access recordAccess, source workitembiz.Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, source, automationmodel.AutomationSetAssignees, dryRun, ctx)
	if err != nil || !command.MatchesAssignment() || command.Execution.AssignmentGeneration < 1 || command.Execution.PublisherID == "" ||
		command.Execution.SharedProject || access.writing == dryRun || input.assigneeResult == nil {
		return automationmodel.AuthorityUnavailable()
	}
	// The caller supplies no IDs or other changes. Resolve the pinned action under the write guard.
	if dryRun {
		input.previewOverlay = nil
	}
	expected := recordUpdate{
		UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Revision: source.Revision},
		assigneeResult:      input.assigneeResult,
	}
	if !reflect.DeepEqual(expected, input) {
		return automationmodel.AuthorityUnavailable()
	}
	return command.Action.ValidateAssignees()
}

func activeAutomationAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		JOIN users u ON u.id = m.user_id
		WHERE (pm.tenant_id, pm.project_id) = ($1, $2) AND pm.member_id = ANY($3::text[])
			AND m.kind = 'human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status = 'active'`,
		tenantID, projectID, ids)
	members, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	eligible := make(map[string]bool, len(members))
	for _, id := range members {
		eligible[id] = true
	}
	return eligible, nil
}

func RequireAutomationAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error {
	eligible, err := activeAutomationAssignees(ctx, tx, tenantID, projectID, memberIDs)
	if err != nil {
		return err
	}
	for _, id := range memberIDs {
		if !eligible[id] {
			return invalid("invalid_assignee", "自动化负责人须为项目内的有效真人成员")
		}
	}
	return nil
}

func automationAssigneeIDs(ctx context.Context, access recordAccess, source workitembiz.Record, creator string,
	command *automationtx.ActionExecution, result *automationmodel.AutomationAssigneeResult,
) ([]string, error) {
	target := command.Action.Assignees
	candidates, err := source.AutomationAssigneeCandidates(target.Kind, target.MemberIDs, creator, target.RoleID, target.OnlyIfUnassigned)
	if err != nil {
		result.MemberIDs, result.AssignedCount = source.AssigneeIDs, len(source.AssigneeIDs)
		return nil, err
	}
	tenantID := access.actor.TenantID()
	ids := append(slices.Clone(candidates), command.Execution.PublisherID)
	if !command.DryRun {
		// Identity changes may be waiting for our project lock. Retry instead of waiting in reverse order.
		if _, err := access.tx.ExecContext(ctx, `SELECT m.id FROM tenant_members m JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.id = ANY($2::text[])
			ORDER BY m.id COLLATE "C" FOR SHARE OF m, u NOWAIT`, tenantID, ids); err != nil {
			return nil, err
		}
	}
	eligible, err := activeAutomationAssignees(ctx, access.tx, tenantID, access.projectID, ids)
	if err != nil {
		return nil, err
	}
	if !eligible[command.Execution.PublisherID] {
		return nil, automationmodel.AssignmentForbidden()
	}
	next, excluded, err := source.AutomationAssignees(target.Mode, candidates, eligible)
	result.ExcludedCount = excluded
	if err != nil {
		result.MemberIDs, result.AssignedCount = next, len(next)
	}
	return next, err
}

func applyPreviewOverlay(record *workitembiz.Record, overlay *automationtx.PreviewSourceOverlay) {
	if overlay == nil {
		return
	}
	if overlay.Status != "" {
		record.Status = overlay.Status
	}
	if overlay.AssigneeIDs != nil {
		record.AssigneeIDs = slices.Clone(overlay.AssigneeIDs)
	}
	if len(overlay.Values) > 0 {
		values := maps.Clone(record.Values)
		if values == nil {
			values = make(map[string]json.RawMessage, len(overlay.Values))
		}
		for id, value := range overlay.Values {
			applyRecordValue(values, id, value)
		}
		record.Values = values
	}
	if overlay.StartDate != nil || overlay.DueDate != nil {
		var next Schedule
		if record.Schedule != nil {
			next = *record.Schedule
		}
		if overlay.StartDate != nil {
			next.StartDate = *overlay.StartDate
		}
		if overlay.DueDate != nil {
			next.DueDate = *overlay.DueDate
		}
		if next.StartDate == "" && next.DueDate == "" && next.EstimateMinutes == nil {
			record.Schedule = nil
		} else {
			record.Schedule = &next
		}
	}
}

func requireAutomationRecordCreation(ctx context.Context, access recordAccess, tx *sql.Tx, actor workitembiz.Actor,
	projectID string, revision int64, input workitembiz.CreateWorkItemInput,
) error {
	command := automationActionFrom(ctx, actor)
	if command == nil || !automationCommandMatchesProject(command, tx, actor, projectID) || command.DryRun ||
		command.Action.Kind != "create_record" || command.Execution.ProjectRevision != revision ||
		access.tx != tx || access.projectID != projectID || automationActionFrom(ctx, access.actor) != command ||
		access.admin || access.projectEditor {
		return automationmodel.AuthorityUnavailable()
	}
	action := command.Action
	title, err := workitemmodel.NormalizeTitle(action.Title)
	if err != nil || !reflect.DeepEqual(workitembiz.CreateWorkItemInput{TypeID: action.TypeID, Title: title, Values: action.Values}, input) {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func requireAutomationStatusTransition(ctx context.Context, access recordAccess, before workitembiz.Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, before, automationTransitionStatus, dryRun, ctx)
	if err != nil || (!dryRun && !access.writing) {
		return applicationOperationForbidden()
	}
	action := command.Action
	if input.Status == nil || *input.Status != action.ToStatusID || action.FromStatusID == "" ||
		action.ToStatusID == "" || action.FromStatusID == action.ToStatusID ||
		input.ExpectedConfigRevision == nil || *input.ExpectedConfigRevision != command.Execution.ProjectRevision ||
		input.Title != nil || input.Values != nil || input.TransitionValues != nil || input.AssigneeIDs != nil ||
		input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil || input.BusinessLineID != nil ||
		input.Schedule != nil || input.scheduleProvided || input.roleAssignmentPatchID != "" || input.batch ||
		len(input.removedDeliverableLinks) != 0 || input.deferRecordAudienceCheck {
		return applicationOperationForbidden()
	}
	if before.HasNodeFlow || before.WorkflowID != action.WorkflowID || before.Status != action.FromStatusID {
		return automationTransitionSourceMismatch()
	}
	return nil
}

func requireAutomationTransitionForm(ctx context.Context, access recordAccess, configRevision int64, form *configmodel.RecordTransitionForm, before workitembiz.Record) error {
	if form == nil {
		return nil
	}
	form, err := access.visibleTransitionForm(ctx, configRevision, before, form)
	if err != nil {
		return err
	}
	// Earlier steps or existing public values may satisfy required transition fields,
	// but the installation must never rely on values it is not allowed to read.
	var readable map[string]bool
	for _, field := range form.Fields {
		if !field.Required {
			continue
		}
		if len(field.ReadRoleIDs) != 0 || len(field.ReadGroupIDs) != 0 {
			return invalid("transition_required_field", "自动化无法提交需要填写必填字段的流转表单")
		}
		if readable == nil {
			var err error
			readable, err = access.readableRecordFieldIDs(ctx, before)
			if err != nil {
				return err
			}
		}
		if !readable[field.ID] || !recordFormHasRequiredValue(field, before.Values[field.ID]) {
			return invalid("transition_required_field", "自动化无法提交需要填写必填字段的流转表单")
		}
	}
	return nil
}

func actorFromAutomationActor(actor automationmodel.Actor) (workitembiz.Actor, error) {
	if actor.AppID != "" || actor.InstallationID != "" {
		subject, err := authz.NewInstallationSubject(actor.TenantID, actor.AppID, actor.InstallationID)
		if err != nil {
			return workitembiz.Actor{}, err
		}
		var bearer authz.InstallationBearer
		if actor.TokenDigest != [32]byte{} {
			bearer, err = authz.NewInstallationBearer(subject, actor.TokenDigest)
			if err != nil {
				return workitembiz.Actor{}, err
			}
		}
		return workitembiz.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}, nil
	}
	subject, err := authz.NewMemberSubject(actor.TenantID, actor.MemberID)
	if err != nil {
		return workitembiz.Actor{}, err
	}
	return workitembiz.Actor{Subject: subject, RequestID: actor.RequestID}, nil
}

func automationWorkerSourceFromRecord(source workitembiz.Record) automationmodel.WorkerSource {
	item := automationmodel.WorkerSource{
		ID: source.ID, TypeID: source.TypeID, WorkflowID: source.WorkflowID, Status: source.Status,
		Revision: source.Revision, RecoveredRevision: source.RecoveredRevision(), ArchivedAt: source.ArchivedAt, HasNodeFlow: source.HasNodeFlow,
	}
	if source.Termination != nil {
		at := source.Termination.At
		item.TerminatedAt = &at
	}
	if source.Freeze != nil {
		at := source.Freeze.At
		item.FrozenAt = &at
	}
	if source.Workflow != nil {
		item.StatusCategory = statusCategory(source.Workflow, source.Status)
	}
	return item
}

func loadAutomationActionWorkItem(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (recordAccess, workitembiz.Record, error) {
	actor, err := actorFromAutomationActor(input.Actor)
	if err != nil {
		return recordAccess{}, workitembiz.Record{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return recordAccess{}, workitembiz.Record{}, err
	}
	source, err := findFullRecord(ctx, tx, actor.TenantID(), input.ProjectID, input.SourceID)
	return access, source, err
}

// TransitionAutomationWorkItemTx executes an automation status transition directly
// through the workitem domain inside the caller's transaction.
func (s *Service) TransitionAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
	ctx = notificationtx.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	if input.DryRun && input.PreviewOverlay != nil {
		applyPreviewOverlay(&source, input.PreviewOverlay)
	}
	if !automationWorkerSourceFromRecord(source).TransitionSourceMatches(input.Action) {
		return "", automationTransitionSourceMismatch()
	}
	access.writing = !input.DryRun
	configRev := input.ConfigRevision
	update := recordUpdate{
		UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{
			Revision:               source.Revision,
			ExpectedConfigRevision: &configRev,
			Status:                 &input.Action.ToStatusID,
		},
		previewOverlay: input.PreviewOverlay,
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	return result.ID, err
}

// UpdateAutomationWorkItemFieldsTx executes an automation field update directly
// through the workitem domain inside the caller's transaction.
func (s *Service) UpdateAutomationWorkItemFieldsTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
	ctx = notificationtx.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	update, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{Revision: source.Revision, Values: input.Action.Values})
	if err != nil {
		return "", err
	}
	update.generatedValues = true
	if input.DryRun && input.PreviewOverlay != nil {
		update.previewOverlay = input.PreviewOverlay
	}
	if execution := automationExecutionForActor(ctx, access.actor); execution != nil && !input.DryRun {
		update.sharedProjectLock = execution.SharedProject
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	if errors.Is(err, errFieldsRequireExclusiveProject) {
		return "", automationmodel.ErrWorkerNeedsExclusiveProject
	}
	return result.ID, err
}

// UpdateAutomationWorkItemDatesTx updates start/due schedule dates directly
// through the workitem domain inside the caller's transaction.
func (s *Service) UpdateAutomationWorkItemDatesTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
	ctx = notificationtx.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	if input.DryRun && input.PreviewOverlay != nil {
		applyPreviewOverlay(&source, input.PreviewOverlay)
	}
	access.writing = !input.DryRun
	update, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{
		Revision: source.Revision,
		Schedule: mergedAutomationSchedule(source.Schedule, input.Action),
	})
	if err != nil {
		return "", err
	}
	if input.DryRun && input.PreviewOverlay != nil {
		update.previewOverlay = input.PreviewOverlay
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	return result.ID, err
}

func (s *Service) AssignAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
	command := automationtx.ActionExecutionForActor(ctx, input.Actor)
	if !command.MatchesAssignment() || !command.MatchesProject(tx, input.Actor, input.ProjectID) ||
		command.DryRun != input.DryRun || (!input.DryRun && input.Actor.RequestID != command.RunID) ||
		command.SourceID != input.SourceID || command.Execution.ProjectRevision != input.ConfigRevision ||
		input.AssigneeResult == nil || !reflect.DeepEqual(command.Action, input.Action) {
		return "", automationmodel.AuthorityUnavailable()
	}
	ctx = notificationtx.WithWriter(ctx, input.Notifications)
	actor, err := actorFromAutomationActor(input.Actor)
	if err != nil {
		return "", err
	}
	access, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return "", err
	}
	access.writing = !input.DryRun
	update := recordUpdate{
		UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Revision: command.SourceRevision},
		previewOverlay:      input.PreviewOverlay,
		assigneeResult:      input.AssigneeResult,
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, input.SourceID, update, input.DryRun)
	if err == nil {
		input.AssigneeResult.MemberIDs, input.AssigneeResult.AssignedCount = result.AssigneeIDs, len(result.AssigneeIDs)
	}
	return result.ID, err
}

// CreateAutomationWorkItemTx executes an automation record creation directly
// through the workitem domain inside the caller's transaction.
func (s *Service) CreateAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
	ctx = notificationtx.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	actor, action := access.actor, input.Action
	projectID, configRevision := input.ProjectID, input.ConfigRevision
	if err := access.requireVisible(ctx, source.ID); err != nil {
		return "", err
	}
	if source.ArchivedAt != nil {
		return "", invisibleRecord()
	}
	title, err := workitemmodel.NormalizeTitle(action.Title)
	if err != nil {
		return "", err
	}
	creationInput := workitembiz.CreateWorkItemInput{TypeID: action.TypeID, Title: title, Values: action.Values}
	opts := recordCreationOptions{initialValues: action.Values}
	if input.DryRun {
		creation, err := s.prepareRecordCreation(ctx, tx, access, actor, projectID, configRevision, creationInput, opts, false)
		if err != nil {
			return "", err
		}
		if err := access.checkAutomationRecordAudience(ctx, creation.Record); err != nil {
			return "", err
		}
		if s.planningHooks.PlanDeliverableAndSchedule.ValidateAutomationDeliverables != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.ValidateAutomationDeliverables(ctx, tx, actor, projectID, access.admin, access.writing, creation.deliverableSource()); err != nil {
				return "", err
			}
		}
		result, err := access.projectRecord(ctx, creation.Record)
		return result.ID, err
	}
	record, err := s.createRecordInTransaction(ctx, tx, access, actor, projectID, configRevision, creationInput, opts)
	if err != nil {
		return "", err
	}
	changed, err := s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, record.ID)
	if err != nil {
		return "", err
	}
	if len(changed) != 0 {
		record, err = findFullRecord(ctx, tx, actor.TenantID(), projectID, record.ID)
		if err != nil {
			return "", err
		}
	}
	result, err := access.projectRecord(ctx, record)
	return result.ID, err
}
