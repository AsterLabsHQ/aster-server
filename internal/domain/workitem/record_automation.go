package workitem

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzread"
	"ones.local/backend/internal/kernel/configmodel"
)

const (
	automationTransitionStatus             = "transition_status"
	automationTransitionSourceMismatchCode = "transition_source_mismatch"
)

func automationTransitionSourceMismatch() error {
	return conflict(automationTransitionSourceMismatchCode, "工作项当前状态或已采用的流程与自动化动作不匹配")
}

func automationActionFrom(ctx context.Context, actor Actor) *automationcontract.ActionExecution {
	return automationcontract.ActionExecutionForActor(ctx, automationContractActor(actor))
}

func automationCommandMatchesProject(command *automationcontract.ActionExecution, tx *sql.Tx, actor Actor, projectID string) bool {
	return command.MatchesProject(tx, automationContractActor(actor), projectID)
}

func automationProjectAccess(ctx context.Context, execution *automationcontract.InstallationExecution, tx *sql.Tx, actor Actor, projectID, scope string) (int64, error) {
	if !execution.MatchesProject(tx, automationContractActor(actor), projectID) ||
		(scope != "" && scope != applicationScopeWorkItemsRead && scope != applicationScopeWorkItemsWrite) {
		return 0, automationcontract.AuthorityUnavailable()
	}
	grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, actor.TenantID(), projectID, actor.InstallationID(), automationcontract.ExecutorScopes(), execution.AuthorizationID, false)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && grant.ApplicationID != actor.ApplicationID()) {
		return 0, automationcontract.AuthorityUnavailable()
	}
	return grant.ProjectRevision, err
}

func requireAutomationAction(access recordAccess, source Record, kind string, dryRun bool, ctx context.Context) (*automationcontract.ActionExecution, error) {
	command := automationActionFrom(ctx, access.actor)
	if command == nil || !automationCommandMatchesProject(command, access.tx, access.actor, access.projectID) ||
		command.DryRun != dryRun || command.Action.Kind != kind || source.ID != command.SourceID ||
		source.Revision != command.SourceRevision || source.TypeID != command.Execution.SourceTypeID ||
		access.admin || access.projectEditor {
		return nil, automationcontract.AuthorityUnavailable()
	}
	return command, nil
}

func requireAutomationFieldUpdate(ctx context.Context, access recordAccess, source Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, source, "set_fields", dryRun, ctx)
	if err != nil {
		return err
	}
	if input.sharedProjectLock != (!dryRun && command.Execution.SharedProject) {
		return automationcontract.AuthorityUnavailable()
	}
	input.sharedProjectLock = false
	expected, err := normalizeRecordUpdate(access.actor, workitemcontract.UpdateRecordTxInput{Revision: source.Revision, Values: command.Action.Values})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationcontract.AuthorityUnavailable()
	}
	return nil
}

func requireAutomationRecordCreation(ctx context.Context, access recordAccess, tx *sql.Tx, actor Actor,
	projectID string, revision int64, input CreateWorkItemInput,
) error {
	command := automationActionFrom(ctx, actor)
	if command == nil || !automationCommandMatchesProject(command, tx, actor, projectID) || command.DryRun ||
		command.Action.Kind != "create_record" || command.Execution.ProjectRevision != revision ||
		access.tx != tx || access.projectID != projectID || automationActionFrom(ctx, access.actor) != command ||
		access.admin || access.projectEditor {
		return automationcontract.AuthorityUnavailable()
	}
	action := command.Action
	title, err := workitemcontract.NormalizeTitle(action.Title)
	if err != nil || !reflect.DeepEqual(CreateWorkItemInput{TypeID: action.TypeID, Title: title, Values: action.Values}, input) {
		return automationcontract.AuthorityUnavailable()
	}
	return nil
}

func requireAutomationStatusTransition(ctx context.Context, access recordAccess, before Record, input recordUpdate, dryRun bool) error {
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

func requireAutomationTransitionForm(form *configmodel.RecordTransitionForm) error {
	if form != nil && slices.ContainsFunc(form.Fields, func(field configmodel.Field) bool { return field.Required }) {
		return invalid("transition_required_field", "自动化无法提交需要填写必填字段的流转表单")
	}
	return nil
}

func actorFromAutomationActor(actor automationcontract.Actor) (Actor, error) {
	if actor.AppID != "" || actor.InstallationID != "" {
		subject, err := authz.NewInstallationSubject(actor.TenantID, actor.AppID, actor.InstallationID)
		if err != nil {
			return Actor{}, err
		}
		var bearer authz.InstallationBearer
		if actor.TokenDigest != [32]byte{} {
			bearer, err = authz.NewInstallationBearer(subject, actor.TokenDigest)
			if err != nil {
				return Actor{}, err
			}
		}
		return Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}, nil
	}
	subject, err := authz.NewMemberSubject(actor.TenantID, actor.MemberID)
	if err != nil {
		return Actor{}, err
	}
	return Actor{Subject: subject, RequestID: actor.RequestID}, nil
}

func automationWorkerSourceFromRecord(source Record) automationcontract.WorkerSource {
	item := automationcontract.WorkerSource{
		ID: source.ID, TypeID: source.TypeID, WorkflowID: source.WorkflowID, Status: source.Status,
		Revision: source.Revision, RecoveredRevision: source.RecoveredRevision(), ArchivedAt: source.ArchivedAt, HasNodeFlow: source.HasNodeFlow,
	}
	if source.Workflow != nil {
		item.StatusCategory = statusCategory(source.Workflow, source.Status)
	}
	return item
}

func loadAutomationActionWorkItem(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (recordAccess, Record, error) {
	actor, err := actorFromAutomationActor(input.Actor)
	if err != nil {
		return recordAccess{}, Record{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return recordAccess{}, Record{}, err
	}
	source, err := findFullRecord(ctx, tx, actor.TenantID(), input.ProjectID, input.SourceID)
	return access, source, err
}

// TransitionAutomationWorkItemTx executes an automation status transition directly
// through the workitem domain inside the caller's transaction.
func (s *Service) TransitionAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
	ctx = notificationcontract.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	if !automationWorkerSourceFromRecord(source).TransitionSourceMatches(input.Action) {
		return "", automationTransitionSourceMismatch()
	}
	access.writing = !input.DryRun
	configRev := input.ConfigRevision
	update := recordUpdate{UpdateRecordTxInput: workitemcontract.UpdateRecordTxInput{
		Revision:               source.Revision,
		ExpectedConfigRevision: &configRev,
		Status:                 &input.Action.ToStatusID,
	}}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	return result.ID, err
}

// UpdateAutomationWorkItemFieldsTx executes an automation field update directly
// through the workitem domain inside the caller's transaction.
func (s *Service) UpdateAutomationWorkItemFieldsTx(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
	ctx = notificationcontract.WithWriter(ctx, input.Notifications)
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	update, err := normalizeRecordUpdate(access.actor, workitemcontract.UpdateRecordTxInput{Revision: source.Revision, Values: input.Action.Values})
	if err != nil {
		return "", err
	}
	if execution := automationExecutionForActor(ctx, access.actor); execution != nil && !input.DryRun {
		update.sharedProjectLock = execution.SharedProject
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	if errors.Is(err, errFieldsRequireExclusiveProject) {
		return "", automationcontract.ErrWorkerNeedsExclusiveProject
	}
	return result.ID, err
}

// CreateAutomationWorkItemTx executes an automation record creation directly
// through the workitem domain inside the caller's transaction.
func (s *Service) CreateAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
	ctx = notificationcontract.WithWriter(ctx, input.Notifications)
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
	title, err := workitemcontract.NormalizeTitle(action.Title)
	if err != nil {
		return "", err
	}
	creationInput := CreateWorkItemInput{TypeID: action.TypeID, Title: title, Values: action.Values}
	if input.DryRun {
		creation, err := s.prepareRecordCreation(ctx, tx, access, actor, projectID, configRevision, creationInput, recordCreationOptions{}, false)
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
	record, err := s.createRecordInTransaction(ctx, tx, access, actor, projectID, configRevision, creationInput, recordCreationOptions{})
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
