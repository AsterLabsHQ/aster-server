package workitem

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/workitemkit"
)

const (
	automationTransitionStatus             = "transition_status"
	automationTransitionSourceMismatchCode = "transition_source_mismatch"
)

func automationTransitionSourceMismatch() error {
	return conflict(automationTransitionSourceMismatchCode, "工作项当前状态或已采用的流程与自动化动作不匹配")
}

func automationActionFrom(ctx context.Context, actor Actor) *automationkit.ActionExecution {
	return automationkit.ActionExecutionForActor(ctx, automationContractActor(actor))
}

func automationCommandMatchesProject(command *automationkit.ActionExecution, tx *sql.Tx, actor Actor, projectID string) bool {
	return command.MatchesProject(tx, automationContractActor(actor), projectID)
}

type automationGrant struct {
	appID           string
	authorizationID int64
	projectRevision int64
}

const automationGrantFrom = ` FROM projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
	WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id, p.id)
	AND i.revoked_at IS NULL AND g.role = 'editor' AND $3::text[] <@ i.authorized_scopes`

func readAutomationGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (automationGrant, error) {
	var grant automationGrant
	err := tx.QueryRowContext(ctx, `SELECT i.application_id, g.authorization_id, COALESCE(p.current_config_revision, 0)`+automationGrantFrom+
		` AND i.id = $4 AND ($5::bigint = 0 OR g.authorization_id = $5)`,
		tenantID, projectID, automationkit.ExecutorScopes(), installationID, authorizationID).
		Scan(&grant.appID, &grant.authorizationID, &grant.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationGrant{}, automationkit.AuthorityUnavailable()
	}
	return grant, err
}

func automationProjectAccess(ctx context.Context, execution *automationkit.InstallationExecution, tx *sql.Tx, actor Actor, projectID, scope string) (int64, error) {
	if !execution.MatchesProject(tx, automationContractActor(actor), projectID) ||
		(scope != "" && scope != applicationScopeWorkItemsRead && scope != applicationScopeWorkItemsWrite) {
		return 0, automationkit.AuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, actor.TenantID(), projectID, actor.InstallationID(), execution.AuthorizationID)
	if err == nil && grant.appID != actor.ApplicationID() {
		return 0, automationkit.AuthorityUnavailable()
	}
	return grant.projectRevision, err
}

func requireAutomationAction(access recordAccess, source Record, kind string, dryRun bool, ctx context.Context) (*automationkit.ActionExecution, error) {
	command := automationActionFrom(ctx, access.actor)
	if command == nil || !automationCommandMatchesProject(command, access.tx, access.actor, access.projectID) ||
		command.DryRun != dryRun || command.Action.Kind != kind || source.ID != command.SourceID ||
		source.Revision != command.SourceRevision || source.TypeID != command.Execution.SourceTypeID ||
		access.admin || access.projectEditor {
		return nil, automationkit.AuthorityUnavailable()
	}
	return command, nil
}

func requireAutomationFieldUpdate(ctx context.Context, access recordAccess, source Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(access, source, "set_fields", dryRun, ctx)
	if err != nil {
		return err
	}
	expected, err := normalizeRecordUpdate(access.actor, workitemkit.UpdateRecordTxInput{Revision: source.Revision, Values: command.Action.Values})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationkit.AuthorityUnavailable()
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
		return automationkit.AuthorityUnavailable()
	}
	action := command.Action
	title, err := workitemkit.NormalizeTitle(action.Title)
	if err != nil || !reflect.DeepEqual(CreateWorkItemInput{TypeID: action.TypeID, Title: title, Values: action.Values}, input) {
		return automationkit.AuthorityUnavailable()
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

func actorFromAutomationActor(actor automationkit.Actor) (Actor, error) {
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

func automationWorkerSourceFromRecord(source Record) automationkit.WorkerSource {
	item := automationkit.WorkerSource{
		ID: source.ID, TypeID: source.TypeID, WorkflowID: source.WorkflowID, Status: source.Status,
		Revision: source.Revision, RecoveredRevision: source.RecoveredRevision(), ArchivedAt: source.ArchivedAt, HasNodeFlow: source.HasNodeFlow,
	}
	if source.Workflow != nil {
		item.StatusCategory = statusCategory(source.Workflow, source.Status)
	}
	return item
}

func (s *Service) loadAutomationActionWorkItem(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (recordAccess, Record, error) {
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
func (s *Service) TransitionAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
	ctx = notificationkit.WithWriter(ctx, input.Notifications)
	access, source, err := s.loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	if !automationWorkerSourceFromRecord(source).TransitionSourceMatches(input.Action) {
		return "", automationTransitionSourceMismatch()
	}
	access.writing = !input.DryRun
	configRev := input.ConfigRevision
	update := recordUpdate{UpdateRecordTxInput: workitemkit.UpdateRecordTxInput{
		Revision:               source.Revision,
		ExpectedConfigRevision: &configRev,
		Status:                 &input.Action.ToStatusID,
	}}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	return result.ID, err
}

// UpdateAutomationWorkItemFieldsTx executes an automation field update directly
// through the workitem domain inside the caller's transaction.
func (s *Service) UpdateAutomationWorkItemFieldsTx(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
	ctx = notificationkit.WithWriter(ctx, input.Notifications)
	access, source, err := s.loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return "", err
	}
	update, err := normalizeRecordUpdate(access.actor, workitemkit.UpdateRecordTxInput{Revision: source.Revision, Values: input.Action.Values})
	if err != nil {
		return "", err
	}
	result, err := s.updateRecordInTransaction(ctx, access, input.ConfigRevision, source.ID, update, input.DryRun)
	return result.ID, err
}

// CreateAutomationWorkItemTx executes an automation record creation directly
// through the workitem domain inside the caller's transaction.
func (s *Service) CreateAutomationWorkItemTx(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
	ctx = notificationkit.WithWriter(ctx, input.Notifications)
	access, source, err := s.loadAutomationActionWorkItem(ctx, tx, input)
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
	title, err := workitemkit.NormalizeTitle(action.Title)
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
	if s.planningHooks.PlanDeliverableAndSchedule.ReconcileDeliverableAutomaticNodes != nil {
		changed, err := s.planningHooks.PlanDeliverableAndSchedule.ReconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, record.ID)
		if err != nil {
			return "", err
		}
		if len(changed) != 0 {
			record, err = findFullRecord(ctx, tx, actor.TenantID(), projectID, record.ID)
			if err != nil {
				return "", err
			}
		}
	}
	result, err := access.projectRecord(ctx, record)
	return result.ID, err
}
