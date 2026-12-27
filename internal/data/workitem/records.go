package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	configmodeltx "github.com/AsterLabsHQ/aster-server/internal/data/tx/configmodel"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const createRecordOperation = "create_record"

var errMissingCrossSpaceWriter = errors.New("cross-space writer is required")

func newSystemID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

type recordCreationOptions struct {
	importID                 string
	origin                   string
	initialValues            map[string]json.RawMessage
	taskTemplateBaseDuration *int
	taskTemplateNewParent    bool
	deliverableBudget        *int
	crossSpaceViewAttachment *resolvedCrossSpaceViewAttachment
}

func (s *Service) normalizeCreateRecordInput(actor workitembiz.Actor, projectID string, input workitembiz.CreateWorkItemInput) (workitembiz.CreateWorkItemInput, error) {
	if actor.IsApplication() && (input.AssigneeIDs != nil || input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil) {
		return workitembiz.CreateWorkItemInput{}, applicationOperationForbidden()
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	if err := validateExpectedRoleDefaultsRevision(input.ExpectedRoleDefaultsRevision); err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	if input.ExpectedCrossSpaceFieldBindingsRevision != nil && *input.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_revision", "预期跨空间关联字段绑定修订号须为非负整数")
	}
	title, err := input.CreationTitle(actor)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	input.Title = title
	if input.Values == nil {
		input.Values = make(map[string]json.RawMessage)
	}
	members, err := workitemmodel.NormalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	input.AssigneeIDs = members
	if input.BusinessLineID != "" && !workitembiz.ConfigIdentifier.MatchString(input.BusinessLineID) {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_business_line", "业务线标识无效")
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected < 0 {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_revision", "预期业务线目录修订号须为非负整数")
	}
	if input.SkipBusinessLineDefault && input.BusinessLineID != "" {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_business_line_default_choice", "业务线选择与跳过默认值须择一提交")
	}
	if input.WorkflowID != "" && !workitembiz.ConfigIdentifier.MatchString(input.WorkflowID) {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_workflow", "流程标识无效")
	}
	if input.ExpectedWorkflowID != nil && (input.WorkflowID != "" || !workitembiz.ConfigIdentifier.MatchString(*input.ExpectedWorkflowID)) {
		return workitembiz.CreateWorkItemInput{}, invalid("invalid_expected_workflow", "预期工作流须使用有效标识，且仅适用于自动选择")
	}
	input.RoleAssignments, err = normalizeRecordRoles(input.RoleAssignments)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	input.Schedule, err = normalizeSchedule(input.Schedule)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	if s.planningHooks.PlanDeliverableAndSchedule.NormalizeCreateTaskTemplate != nil {
		input.TaskTemplate, err = s.planningHooks.PlanDeliverableAndSchedule.NormalizeCreateTaskTemplate(actor, input.TaskTemplate)
		if err != nil {
			return workitembiz.CreateWorkItemInput{}, err
		}
	}
	input.InitialLinks, err = normalizeCreateRecordInitialLinks(input.InitialLinks)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	input.CrossSpaceFieldValues, err = crossspacemodel.NormalizeFieldValues(projectID, input.CrossSpaceFieldValues)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	return input, nil
}

// CreateWorkItem creates one work item, replaying an accepted idempotency key.
func (s *Service) CreateWorkItem(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.CreateWorkItemInput, key string) (workitembiz.Record, error) {
	if len(key) > 128 {
		return workitembiz.Record{}, invalid("invalid_idempotency_key", "幂等键最多 128 字节")
	}
	var err error
	input, err = s.normalizeCreateRecordInput(actor, projectID, input)
	if err != nil {
		return workitembiz.Record{}, err
	}
	var viewAnchorProject string
	if guard := input.CrossSpaceRelatedView; guard != nil {
		if err := guard.ValidateForProject(projectID); err != nil {
			return workitembiz.Record{}, err
		}
		if key == "" {
			return workitembiz.Record{}, invalid("invalid_idempotency_key", "从跨空间关联视图新建工作项须提供幂等键")
		}
		if input.ExpectedConfigRevision == nil {
			return workitembiz.Record{}, invalid("invalid_revision", "从跨空间关联视图新建工作项须提供目标项目配置修订号")
		}
		viewAnchorProject = guard.AnchorProjectID
	}
	guardedInitialLinks := slices.ContainsFunc(input.InitialLinks, func(link CreateRecordInitialLink) bool { return link.ViewID != "" })
	if guardedInitialLinks && input.ExpectedConfigRevision == nil {
		return workitembiz.Record{}, invalid("invalid_revision", "从关联视图创建工作项须指定预期项目配置修订号")
	}
	payload := input
	payload.ExpectedConfigRevision = nil
	payload.ExpectedWorkflowID = nil
	payload.ExpectedRoleDefaultsRevision = nil
	payload.ExpectedCrossSpaceFieldBindingsRevision = nil
	payload.ExpectedBusinessLineDirectoryRevision = nil
	guardCalendar := input.TaskTemplate != nil && input.TaskTemplate.ScheduleDirection != ""
	if input.TaskTemplate != nil && (guardCalendar || input.TaskTemplate.ExpectedBusinessLineDirectoryRevision != nil) {
		template := *input.TaskTemplate
		template.ExpectedCalendarRevision = nil
		template.ExpectedBusinessLineDirectoryRevision = nil
		if s.planningHooks.PlanDeliverableAndSchedule.NormalizeCreateTaskTemplate != nil {
			payload.TaskTemplate, err = s.planningHooks.PlanDeliverableAndSchedule.NormalizeCreateTaskTemplate(actor, &template)
			if err != nil {
				return workitembiz.Record{}, err
			}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return workitembiz.Record{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	var dateRules workitemmodel.DateRulePlan
	var dateRuleProjects []string
	if s.planningHooks.RecordPendingDateRuleOnCreate.Plan != nil {
		var resolve workitemtx.ResolvePreset
		if input.PresetID != "" {
			resolve = func(ctx context.Context, tx *sql.Tx, revision int64, definition configmodel.ProjectDefinition) (workitembiz.CreateWorkItemInput, error) {
				access, err := loadRecordAccess(ctx, tx, actor, projectID)
				if err != nil {
					return workitembiz.CreateWorkItemInput{}, err
				}
				access.projectDefinitions = recordProjectDefinitions{revision: definition}
				applied, _, err := access.applyRecordPreset(ctx, revision, input)
				return applied, err
			}
		}
		dateRules = s.planningHooks.RecordPendingDateRuleOnCreate.Plan(ctx, actor, projectID, input, key, resolve)
		if dateRules != nil {
			dateRuleProjects = dateRules.ProjectIDs()
		}
	}
	if s.recordCreation == nil {
		return workitembiz.Record{}, errors.New("work item creation use case not configured")
	}
	return s.recordCreation.Create(ctx, &RecordCreationRequest{
		service: s, actor: actor, projectID: projectID, input: input, viewAnchorProject: viewAnchorProject,
		dateRules: dateRules, dateRuleProjects: dateRuleProjects,
		receiptScope: workitemmodel.NewIdempotencyReceiptScope(actor, projectID, createRecordOperation, key),
		digest:       sha256.Sum256(body),
	})
}

type createRecordReceipt struct {
	workitembiz.Record
	WorkItemRevision            workitembiz.WorkItemRevision `json:"workItemRevision"`
	TaskTemplateSelectorFieldID string                       `json:"taskTemplateSelectorFieldId,omitempty"`
}

func recordReceipt(projected workitembiz.Record, attributes map[string]json.RawMessage) workitembiz.Record {
	values := make(map[string]json.RawMessage, len(projected.Values))
	for id := range projected.Values {
		if value, exists := attributes[id]; exists {
			values[id] = value
		}
	}
	projected.Values = values
	return projected
}

func (s *Service) projectRecordReplay(ctx context.Context, tx *sql.Tx, access recordAccess, tenantID, projectID string, receipt workitembiz.Record, useActiveRecord bool, selectorFieldID string) (workitembiz.Record, error) {
	if err := access.requireRecordVisibility(ctx, receipt.ID, useActiveRecord); err != nil {
		return workitembiz.Record{}, err
	}
	current, err := findFullRecordIncludingArchived(ctx, tx, tenantID, projectID, receipt.ID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	if useActiveRecord {
		return access.projectRecord(ctx, current)
	}
	receipt.RoleAssignments = current.RoleAssignments
	if selectorFieldID != "" {
		allowed, err := access.canReadTaskTemplateSelector(ctx, current, selectorFieldID, true)
		if err != nil {
			return workitembiz.Record{}, err
		}
		if !allowed {
			receipt.TaskTemplateApplication = nil
		}
	}
	if application := receipt.TaskTemplateApplication; application != nil {
		var accessErr error
		if s.planningHooks.PlanDeliverableAndSchedule.CheckTaskTemplateReplayNodeAccess != nil {
			accessErr = s.planningHooks.PlanDeliverableAndSchedule.CheckTaskTemplateReplayNodeAccess(ctx, tx, access.actor, projectID, access.admin, access.writing, current.ID, application.TemplateID, false)
		}
		if accessErr != nil {
			var domain *errs.Error
			if !errors.As(accessErr, &domain) || (domain.Status != 403 && domain.Status != 404) {
				return workitembiz.Record{}, accessErr
			}
			receipt.TaskTemplateApplication = nil
		} else {
			for _, id := range application.TaskIDs {
				if err := access.requireRecordVisibility(ctx, id, access.actor.IsApplication()); err != nil {
					return workitembiz.Record{}, err
				}
			}
		}
	}
	return access.projectRecord(ctx, receipt)
}

type recordCreation struct {
	workitembiz.Record
	isTask                   bool
	configRevision           int64
	flow                     *recordFlowSnapshot
	taskDeliverables         *configmodel.ProjectPlanDeliverables
	deliverableBudget        *int
	crossSpaceLinks          []crossspacemodel.CreateCrossSpaceRecordLinkInput
	crossSpaceViewAttachment *resolvedCrossSpaceViewAttachment
	holdInitialNode          bool
	businessLineSpaceID      string
	nodeAssignees            map[string][]string
	ownerNodeID              string
	owner                    workitemmodel.Record
	importID                 string
	origin                   string
}

func (creation recordCreation) deliverableSource() workitemmodel.DeliverableSource {
	var nodeFlow *configmodel.ProjectNodeFlow
	if creation.flow != nil {
		nodeFlow = creation.flow.NodeFlow
	}
	return workitemmodel.DeliverableSource{
		Record:            creation.Record,
		IsTask:            creation.isTask,
		ConfigRevision:    creation.configRevision,
		NodeFlow:          nodeFlow,
		TaskDeliverables:  creation.taskDeliverables,
		DeliverableBudget: creation.deliverableBudget,
	}
}

func staleWorkflowSelection() error {
	return conflict("stale_workflow_selection", "自动选择的工作流与预期不一致，请刷新创建表单后重试")
}

func (s *Service) prepareRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, actor workitembiz.Actor, projectID string, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions, write bool,
) (recordCreation, error) {
	if err := input.RequireResolvedPreset(); err != nil {
		return recordCreation{}, err
	}
	isTask, workflowJSON, err := access.loadCreatableRecordTypeWithWorkflow(ctx, input.TypeID, write)
	if err != nil {
		return recordCreation{}, err
	}
	creation := recordCreation{
		isTask: isTask, configRevision: configRevision, ownerNodeID: input.OwnerNodeID,
		crossSpaceViewAttachment: opts.crossSpaceViewAttachment, importID: opts.importID,
		origin: opts.origin, deliverableBudget: opts.deliverableBudget,
	}
	if input.OwnerNodeID != "" && (input.OwnerID == "" || !workitembiz.ConfigIdentifier.MatchString(input.OwnerNodeID)) {
		return recordCreation{}, invalid("invalid_task_owner_node", "请为节点任务提供所属工作项和有效节点")
	}
	if input.OwnerID != "" {
		if !creation.isTask {
			return recordCreation{}, invalid("task_fields_only", "所属工作项仅适用于任务")
		}
		if !workitembiz.ValidWorkItemID(input.OwnerID) {
			return recordCreation{}, invalid("invalid_owner", "请选择有效的归属工作项")
		}
		if err := access.requireVisible(ctx, input.OwnerID); err != nil {
			return recordCreation{}, err
		}
		parent, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, input.OwnerID)
		if err != nil {
			return recordCreation{}, err
		}
		creation.owner = parent
		if err := requireRecordMutable(parent); err != nil {
			return recordCreation{}, err
		}
		if input.OwnerNodeID != "" && s.planningHooks.InsertTaskOnCreate.ValidateTaskOwnerNode != nil {
			if err := s.planningHooks.InsertTaskOnCreate.ValidateTaskOwnerNode(ctx, tx, actor, projectID, access.admin, access.writing, parent, input.OwnerNodeID, !opts.taskTemplateNewParent); err != nil {
				return recordCreation{}, err
			}
		}
	}
	if err := validateAssignees(ctx, tx, actor.TenantID(), projectID, input.AssigneeIDs); err != nil {
		return recordCreation{}, err
	}
	workflow, err := decodeWorkflow(workflowJSON)
	if err != nil {
		return recordCreation{}, err
	}
	if input.Values == nil {
		input.Values = map[string]json.RawMessage{}
	}
	if input.AssigneeIDs == nil {
		input.AssigneeIDs = []string{}
	}
	result := workitembiz.Record{
		TypeID: input.TypeID, Title: input.Title, Status: workflow.InitialStatusID,
		Values: input.Values, Revision: 1, OwnerID: input.OwnerID, AssigneeIDs: input.AssigneeIDs, Workflow: workflow,
		Schedule: input.Schedule,
	}
	definition, err := access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, configRevision)
	if err != nil {
		return recordCreation{}, err
	}
	kind, err := configuredProjectType(definition, input.TypeID)
	if err != nil {
		return recordCreation{}, err
	}
	if isTask {
		creation.taskDeliverables = kind.PlanDeliverables
	}
	if len(input.RoleAssignments) > 0 {
		roles := projectWorkflowRoleDefinitions(definition, kind)
		result.RoleAssignments, err = validateRecordRoleAssignments(ctx, tx, actor, projectID, roles, input.RoleAssignments, nil, false, write)
		if err != nil {
			return recordCreation{}, err
		}
	}
	if err := access.checkFieldWrites(ctx, result, input.Values); err != nil {
		return recordCreation{}, err
	}
	result.Values, err = workitemmodel.RecordCreationValues(input.Values, opts.initialValues, definition, kind)
	if err != nil {
		return recordCreation{}, access.describeFieldError(ctx, result, nil, err)
	}
	fields := projectTypeFields(definition, kind)
	members := make(map[string]struct{})
	for id, value := range input.Values {
		collectNewFieldMembers(members, fields[id], nil, value)
	}
	if err := validateNewFieldMembers(ctx, tx, actor.TenantID(), projectID, members); err != nil {
		return recordCreation{}, err
	}
	if err := validateCreateFormFields(definition, kind, result.Values); err != nil {
		return recordCreation{}, access.describeFieldError(ctx, result, nil, err)
	}
	selection, err := resolveProjectCreateBusinessLine(ctx, tx, actor.TenantID(), projectID, kind.BusinessLineForm, result.Values, businessLineChoiceFromInput(input), write)
	if err != nil {
		return recordCreation{}, err
	}
	result.BusinessLineID, creation.businessLineSpaceID = selection.id, selection.spaceID
	workflowID := workitemmodel.SelectRecordCreationWorkflowForBusinessLine(kind, input.WorkflowID, result.Values, selection.routingKey)
	if input.ExpectedWorkflowID != nil && workflowID != *input.ExpectedWorkflowID {
		return recordCreation{}, staleWorkflowSelection()
	}
	inactiveRoles, err := effectiveInactiveRecordRoleIDs(kind, input.RoleAppearanceOverrides, selection.routingKey, result.Values)
	if err != nil {
		return recordCreation{}, err
	}
	result.SetInactiveRoleIDs(inactiveRoles)
	if err := validateInactiveRoleAssignments(result.RoleAssignments, inactiveRoles); err != nil {
		return recordCreation{}, err
	}
	flow, err := workitemmodel.BuildRecordFlow(definition, kind, workflowID, workflow)
	if err != nil {
		return recordCreation{}, err
	}
	flow.Apply(&result, workflowID)
	creation.crossSpaceLinks, err = prepareCrossSpaceFieldLinks(ctx, access, kind, workflowID, input.CrossSpaceFieldValues,
		input.ExpectedCrossSpaceFieldBindingsRevision, opts.crossSpaceViewAttachment)
	if err != nil {
		return recordCreation{}, err
	}
	if err := access.applyRecordRoleDefaults(ctx, kind, input.RoleAssignments, &result, selection.routingKey, selection.ancestorRoutingKeys...); err != nil {
		return recordCreation{}, err
	}
	if err := validateCreateFormRoles(definition, kind, result.RoleAssignments, result.InactiveRoleIDs()...); err != nil {
		return recordCreation{}, err
	}
	creation.nodeAssignees, err = access.planRecordNodeAssigneeDefaults(ctx, flow, result, selection.routingKey)
	if err != nil {
		return recordCreation{}, err
	}
	result.Status = flow.InitialStatusID
	creation.flow = &flow
	creation.Record = result
	return creation, nil
}

func (s *Service) createRecordInTransaction(ctx context.Context, tx *sql.Tx, access recordAccess, actor workitembiz.Actor, projectID string, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions,
) (workitembiz.Record, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		if err := requireAutomationRecordCreation(ctx, access, tx, actor, projectID, configRevision, input); err != nil {
			return workitembiz.Record{}, err
		}
	}
	creation, initialLinks, err := s.stageRecordWithInitialLinks(ctx, tx, access, actor, projectID, configRevision, input, opts)
	if err != nil {
		return workitembiz.Record{}, err
	}
	if err := s.finishRecordWithInitialLinks(ctx, access, creation, initialLinks); err != nil {
		return workitembiz.Record{}, err
	}
	return creation.Record, nil
}

func (s *Service) stageRecordWithInitialLinks(ctx context.Context, tx *sql.Tx, access recordAccess, actor workitembiz.Actor, projectID string, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions,
) (recordCreation, []workitemmodel.LinkEvent, error) {
	creation, err := s.stageRecordCreation(ctx, tx, access, actor, projectID, configRevision, input, opts)
	if err != nil {
		return recordCreation{}, nil, err
	}
	initialLinks, err := s.stageInitialRecordLinks(ctx, access, configRevision, creation, input.InitialLinks)
	if err != nil {
		return recordCreation{}, nil, err
	}
	return creation, initialLinks, nil
}

func (s *Service) stageInitialRecordLinks(ctx context.Context, access recordAccess, configRevision int64, creation recordCreation, links []CreateRecordInitialLink) ([]workitemmodel.LinkEvent, error) {
	initialLinks, err := s.createInitialRecordLinks(ctx, access, configRevision, creation.ID, links)
	if err != nil {
		return nil, err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, creation.ID); err != nil {
		return nil, err
	}
	return initialLinks, nil
}

func (s *Service) finishRecordWithInitialLinks(ctx context.Context, access recordAccess, creation recordCreation, initialLinks []workitemmodel.LinkEvent) error {
	if attachment := creation.crossSpaceViewAttachment; attachment != nil {
		if err := requireCrossSpaceRelatedViewFilterMatch(ctx, access, attachment.filter, creation.ID); err != nil {
			return err
		}
	}
	if err := s.finishRecordCreation(ctx, access, creation, initialLinks); err != nil {
		return err
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if len(creation.crossSpaceLinks) != 0 {
		write := s.crossSpaceHooksFor(ctx).Writer.WriteInitialLinks
		if write == nil {
			return errMissingCrossSpaceWriter
		}
		input := crossspacemodel.InitialLinksInput{
			ProjectID: projectID, RecordID: creation.ID, Links: creation.crossSpaceLinks,
		}
		if attachment := creation.crossSpaceViewAttachment; attachment != nil {
			input.ViewRelationID = attachment.link.RelationID
			input.ExpectedViewRelationRevision = attachment.relationRevision
		}
		if err := write(ctx, tx, crossSpaceActorFor(actor), input); err != nil {
			return err
		}
	}
	if attachment := creation.crossSpaceViewAttachment; attachment != nil {
		targets := []workitembiz.RelatedViewAttachTarget{{ProjectID: projectID, RecordID: creation.ID}}
		return requireCrossSpaceRelatedViewWriteFilter(ctx, tx, actor, attachment.link.TargetProjectID, attachment.link.TargetRecordID, attachment.viewID, targets)
	}
	return nil
}

func (s *Service) stageRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, actor workitembiz.Actor, projectID string, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions,
) (recordCreation, error) {
	creation, err := s.prepareRecordCreation(ctx, tx, access, actor, projectID, configRevision, input, opts, true)
	if err != nil {
		return recordCreation{}, err
	}
	return s.stagePreparedRecordCreation(ctx, tx, access, actor, projectID, configRevision, input, opts, creation)
}

func (s *Service) stagePreparedRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, actor workitembiz.Actor, projectID string, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions, creation recordCreation,
) (recordCreation, error) {
	var err error
	creation.ID, err = newSystemID()
	if err != nil {
		return recordCreation{}, err
	}
	number, err := allocateRecordNumber(ctx, tx, actor.TenantID(), projectID, configRevision, creation.TypeID)
	if err != nil {
		return recordCreation{}, err
	}
	creation.DisplayCode = number.displayCode
	result := creation.Record
	if err := s.pinRecordFlow(ctx, tx, actor.TenantID(), projectID, configRevision, result, *creation.flow); err != nil {
		return recordCreation{}, err
	}
	attributes, err := json.Marshal(result.Values)
	if err != nil {
		return recordCreation{}, err
	}
	inactiveRoleIDs, err := recordInactiveRoleIDsColumn(result.InactiveRoleIDs())
	if err != nil {
		return recordCreation{}, err
	}
	startDate, dueDate, estimateMinutes := scheduleColumns(result.Schedule)
	if err := (recordCommandWriter{effects: s.recordWrites}).CreateRecordTx(ctx, tx, workitemtx.CreateRecordRow{
		TenantID: actor.TenantID(), ProjectID: projectID, ID: result.ID, TypeID: result.TypeID, Title: result.Title, Status: result.Status,
		Attributes: string(attributes), ConfigRevision: configRevision,
		PlannedStartDate: startDate, PlannedDueDate: dueDate, EstimateMinutes: estimateMinutes, FlowKey: result.WorkflowID,
		CreatedByMemberID: actor.MemberID(), BusinessLineID: result.BusinessLineID, BusinessLineSpaceID: creation.businessLineSpaceID,
		InactiveRoleIDs: inactiveRoleIDs, NumberSeriesID: number.seriesID, RecordNumber: number.number,
	}); err != nil {
		return recordCreation{}, err
	}
	fieldIDs := slices.Sorted(maps.Keys(result.Values))
	if err := s.syncRecordSearchText(ctx, tx, actor.TenantID(), projectID, result, true, fieldIDs); err != nil {
		return recordCreation{}, err
	}
	if err := claimRecordAttachments(ctx, tx, actor, projectID, result, fieldIDs); err != nil {
		return recordCreation{}, err
	}
	if creation.isTask && s.planningHooks.InsertTaskOnCreate.InsertTask != nil {
		if err := s.planningHooks.InsertTaskOnCreate.InsertTask(ctx, tx, actor, projectID, access.admin, access.writing, result, input.OwnerID, input.OwnerNodeID, opts.taskTemplateBaseDuration); err != nil {
			return recordCreation{}, err
		}
	}
	if len(input.AssigneeIDs) > 0 {
		if err := (recordAssignmentWriter{}).ReplaceRecordAssigneesTx(ctx, tx, actor.TenantID(), projectID, result.ID, input.AssigneeIDs); err != nil {
			return recordCreation{}, err
		}
	}
	if len(result.RoleAssignments) > 0 {
		if err := (recordAssignmentWriter{}).ReplaceRecordRoleAssignmentsTx(ctx, tx, actor.TenantID(), projectID, result.ID, "", result.RoleAssignments); err != nil {
			return recordCreation{}, err
		}
	}
	return creation, nil
}

func (s *Service) finishRecordCreation(ctx context.Context, access recordAccess, creation recordCreation, initialLinks []workitemmodel.LinkEvent) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	result := creation.Record
	owners, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID(), projectID, result.ID, creation.nodeAssignees)
	if err != nil {
		return err
	}
	var startedNode *configmodel.RecordNodeAttempt
	if creation.flow != nil && creation.flow.NodeFlow != nil {
		if s.planningHooks.InsertNodePresetDependencies != nil {
			if err := s.planningHooks.InsertNodePresetDependencies(ctx, tx, actor.TenantID(), projectID, result.ID, *creation.flow.NodeFlow); err != nil {
				return err
			}
		}
		if !creation.holdInitialNode {
			state := newRecordNodeState(*creation.flow.NodeFlow)
			if err := saveRecordNodeState(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, result.ID, state); err != nil {
				return err
			}
			startedNode = &state.Attempts[0]
		}
	}
	data := map[string]any{"typeId": result.TypeID, "ownerId": result.OwnerID, "assigneeIds": result.AssigneeIDs}
	if result.DisplayCode != "" {
		data["displayCode"] = result.DisplayCode
	}
	if result.BusinessLineID != "" {
		data["businessLineId"] = result.BusinessLineID
	}
	if result.Schedule != nil {
		data["schedule"] = result.Schedule
	}
	addEventWorkflows(data, "", result.WorkflowID)
	if result.Status != "" {
		data["status"] = result.Status
	}
	if category := statusCategory(result.Workflow, result.Status); category != "" {
		data["statusCategory"] = category
	}
	if creation.importID != "" {
		data["origin"] = "import"
		data["importId"] = creation.importID
	} else if creation.origin != "" {
		data["origin"] = creation.origin
	}
	changes := recordContentChanges(workitembiz.Record{}, result, slices.Sorted(maps.Keys(result.Values)))
	rows := writtenRecord(projectID, result)
	if creation.owner.ID != "" {
		rows.Related = eventRecord(projectID, creation.owner)
	}
	if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.created", recordResource(result), data, changes, nil, rows); err != nil {
		return err
	}
	if creation.ownerNodeID != "" && s.planningHooks.InsertTaskOnCreate.AppendTaskNodeChanged != nil {
		if err := s.planningHooks.InsertTaskOnCreate.AppendTaskNodeChanged(ctx, tx, actor, projectID, result.OwnerID, result, "", creation.ownerNodeID); err != nil {
			return err
		}
	}
	for _, link := range initialLinks {
		if err := s.appendLinkEvent(ctx, tx, actor, projectID, "work_item.linked", link); err != nil {
			return err
		}
	}
	if len(result.RoleAssignments) > 0 {
		if err := s.appendRecordRolesChangedFrom(ctx, tx, actor, projectID, workitembiz.Record{}, result, changedRecordRoles(nil, result.RoleAssignments)); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(owners)) {
		if err := s.appendRecordNodeAssigneesChanged(ctx, tx, actor, projectID, result, id, nil, owners[id]); err != nil {
			return err
		}
	}
	if startedNode != nil {
		if err := s.appendRecordNodeActivated(ctx, tx, actor, projectID, result, *startedNode, creation.importID != ""); err != nil {
			return err
		}
	}
	if s.planningHooks.PlanDeliverableAndSchedule.GenerateDeliverables != nil {
		if err := s.planningHooks.PlanDeliverableAndSchedule.GenerateDeliverables(ctx, tx, actor, projectID, access.admin, access.writing, creation.deliverableSource()); err != nil {
			return err
		}
	}
	if statusCategory(result.Workflow, result.Status) == "done" && s.planningHooks.PlanDeliverableAndSchedule.RequirePlanDeliverablesCompleted != nil {
		return s.planningHooks.PlanDeliverableAndSchedule.RequirePlanDeliverablesCompleted(ctx, tx, actor.TenantID(), projectID, result, "", creation.taskDeliverables)
	}
	return nil
}

type recordUpdate struct {
	workitemtx.UpdateRecordTxInput
	workItemRevision                workitembiz.WorkItemRevision
	scheduleProvided                bool
	batch                           bool
	batchTransitionAttachmentClaims map[string]string
	roleAssignmentPatchID           string
	preserveNodeAssignees           bool
	removedDeliverableLinks         []workitembiz.Link
	deferRecordAudienceCheck        bool
	sharedProjectLock               bool
	generatedValues                 bool
	previewOverlay                  *automationtx.PreviewSourceOverlay
	assigneeResult                  *automationmodel.AutomationAssigneeResult
	activeMembers                   map[string]bool
	edits                           *batchEdits
	recordType                      *configmodel.ProjectWorkItemType
}

var errFieldsRequireExclusiveProject = errors.New("field update needs the exclusive project lock")

func (input recordUpdate) ordinaryFieldsOnly() bool {
	return input.Status == nil && input.TransitionValues == nil && input.BusinessLineID == nil &&
		!input.scheduleProvided && input.AssigneeIDs == nil && input.assigneeResult == nil && input.RoleAssignments == nil &&
		len(input.RoleAppearanceOverrides) == 0 && input.roleAssignmentPatchID == "" &&
		len(input.removedDeliverableLinks) == 0 && !input.deferRecordAudienceCheck && input.CrossSpaceStatus == nil
}

func normalizeRecordUpdate(actor workitembiz.Actor, input workitemtx.UpdateRecordTxInput) (recordUpdate, error) {
	return normalizeRecordUpdateInput(actor, input, input.Revision > 0)
}

func normalizeRecordUpdateInput(actor workitembiz.Actor, input workitemtx.UpdateRecordTxInput, validRevision bool) (recordUpdate, error) {
	if actor.IsApplication() && (input.AssigneeIDs != nil || input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil || input.Status != nil || input.TransitionValues != nil) {
		return recordUpdate{}, applicationOperationForbidden()
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return recordUpdate{}, invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	if input.TransitionValues != nil && input.Status == nil {
		return recordUpdate{}, invalid("unexpected_transition_values", "提交流转表单时须选择目标状态")
	}
	if input.RoleAssignments != nil && input.Status != nil {
		return recordUpdate{}, invalid("role_status_update_conflict", "请先更新角色分配，再流转工作项")
	}
	if len(input.RoleAppearanceOverrides) > 80 {
		return recordUpdate{}, invalidRecordRoleAppearanceOverride()
	}
	if len(input.RoleAppearanceOverrides) > 0 && (input.Status != nil || input.RoleAssignments != nil) {
		return recordUpdate{}, invalid("role_appearance_update_conflict", "请先更新角色出现状态，再分配人员或流转工作项")
	}
	if !validRevision || (input.Status == nil && input.AssigneeIDs == nil && input.Title == nil && input.Values == nil && input.Schedule == nil && input.RoleAssignments == nil && len(input.RoleAppearanceOverrides) == 0 && input.BusinessLineID == nil) {
		return recordUpdate{}, invalid("invalid_update", "提交有效修订号和至少一项变更")
	}
	if input.BusinessLineID != nil && *input.BusinessLineID != "" && !workitembiz.ConfigIdentifier.MatchString(*input.BusinessLineID) {
		return recordUpdate{}, invalid("invalid_business_line", "业务线标识无效")
	}
	var err error
	input.RoleAssignments, err = normalizeRecordRoles(input.RoleAssignments)
	if err != nil {
		return recordUpdate{}, err
	}
	if input.AssigneeIDs != nil {
		input.AssigneeIDs, err = workitemmodel.NormalizeAssignees(input.AssigneeIDs)
		if err != nil {
			return recordUpdate{}, err
		}
	}
	scheduleProvided := input.Schedule != nil
	input.Schedule, err = normalizeSchedule(input.Schedule)
	if err != nil {
		return recordUpdate{}, err
	}
	return recordUpdate{
		UpdateRecordTxInput:      input,
		workItemRevision:         input.WorkItemRevision,
		scheduleProvided:         scheduleProvided,
		roleAssignmentPatchID:    input.RoleAssignmentPatchID,
		removedDeliverableLinks:  input.RemovedDeliverableLinks,
		deferRecordAudienceCheck: input.DeferRecordAudienceCheck,
	}, nil
}

// UpdateWorkItem changes one work item guarded by its scoped revision.
func (s *Service) UpdateWorkItem(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.UpdateWorkItemInput) (workitembiz.Record, error) {
	txInput := workitemtx.UpdateRecordTxInput{
		ExpectedConfigRevision:  input.ExpectedConfigRevision,
		Title:                   input.Title,
		BusinessLineID:          input.BusinessLineID,
		Values:                  input.Values,
		Status:                  input.Status,
		AssigneeIDs:             input.AssigneeIDs,
		Schedule:                input.Schedule,
		RoleAssignments:         input.RoleAssignments,
		RoleAppearanceOverrides: input.RoleAppearanceOverrides,
		TransitionValues:        input.TransitionValues,
		WorkItemRevision:        input.Revision,
	}
	update, err := normalizeRecordUpdateInput(actor, txInput, input.Revision.Valid())
	if err != nil {
		return workitembiz.Record{}, err
	}
	update.workItemRevision = input.Revision
	return s.updateRecordCommand(ctx, actor, projectID, recordID, update)
}

// UpdateRecord changes one work item guarded by a numeric revision.
func (s *Service) UpdateRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitemtx.UpdateRecordTxInput) (workitembiz.Record, error) {
	update, err := normalizeRecordUpdate(actor, input)
	if err != nil {
		return workitembiz.Record{}, err
	}
	return s.updateRecordCommand(ctx, actor, projectID, recordID, update)
}

func (s *Service) updateRecordCommand(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, update recordUpdate) (workitembiz.Record, error) {
	var result workitembiz.Record
	write := func(tx *sql.Tx, configRevision int64) error {
		if update.workItemRevision != "" && actor.IsApplication() {
			// The write authority already holds the installation row.
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, !update.sharedProjectLock); err != nil {
				return err
			}
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if update.sharedProjectLock {
			if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
				return err
			}
		}
		result, err = s.updateRecordInTransaction(ctx, access, configRevision, recordID, update, false)
		if err == nil && update.workItemRevision != "" {
			result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
		}
		return err
	}
	var err error
	if update.ordinaryFieldsOnly() {
		update.sharedProjectLock = true
		err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, write)
		if errors.Is(err, errFieldsRequireExclusiveProject) {
			// End the classification transaction before taking the exclusive
			// project lock. An in-place upgrade could deadlock with a peer.
			update.sharedProjectLock = false
			err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, false, write)
		}
	} else {
		guardTenant := update.Status != nil && !actor.IsApplication()
		err = s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScopeWorkItemsWrite, guardTenant, write)
	}
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func (s *Service) updateRecordInTransaction(ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate, dryRun bool) (workitembiz.Record, error) {
	return s.applyRecordUpdate(ctx, access, configRevision, recordID, input, dryRun, input.CrossSpaceStatus)
}

func crossSpaceStatusWriteMatches(write *workitemtx.CrossSpaceStatusWriteInput, ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate, dryRun bool) bool {
	cause := automationtx.CauseFrom(ctx, access.tx, access.actor.TenantID())
	return write.Tx != nil && write.Tx == access.tx && write.JobID != "" && write.TenantID != "" &&
		access.actor.IsSystem() && access.actor.TenantID() == write.TenantID &&
		cause.ProjectID == write.Cause.ProjectID && cause.RunID == write.Cause.RunID &&
		access.writing && !access.admin && !access.projectEditor &&
		write.ProjectID == access.projectID && write.RecordID == recordID &&
		configRevision == write.ConfigRevision && input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision == write.ConfigRevision &&
		input.Revision == write.Revision && input.Status != nil && *input.Status == write.ToStatus &&
		!dryRun && !input.batch && !input.scheduleProvided && !input.deferRecordAudienceCheck &&
		input.Title == nil && input.Values == nil && input.TransitionValues == nil && input.BusinessLineID == nil &&
		input.Schedule == nil && input.AssigneeIDs == nil && input.RoleAssignments == nil && input.RoleAppearanceOverrides == nil &&
		input.roleAssignmentPatchID == "" && input.ImportID == "" && input.activeMembers == nil && input.recordType == nil &&
		len(input.batchTransitionAttachmentClaims) == 0 && len(input.removedDeliverableLinks) == 0
}

func crossSpaceStatusAuditFor(write *workitemtx.CrossSpaceStatusWriteInput, toStatusCategory string, archivedAt *time.Time, archiveOnEnter bool, cause automationmodel.Cause) *workitemtx.CrossSpaceStatusAudit {
	audit := &workitemtx.CrossSpaceStatusAudit{
		Tx:               write.Tx,
		TenantID:         write.TenantID,
		ProjectID:        write.ProjectID,
		JobID:            write.JobID,
		RecordID:         write.RecordID,
		RecordRevision:   write.Revision + 1,
		FromStatus:       write.FromStatus,
		ToStatus:         write.ToStatus,
		ToStatusCategory: toStatusCategory,
		CauseProjectID:   cause.ProjectID,
		CauseRunID:       cause.RunID,
	}
	if archiveOnEnter && archivedAt != nil {
		audit.ArchivedAt = *archivedAt
	}
	return audit
}

func (s *Service) applyRecordUpdate(ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate,
	dryRun bool, crossSpaceStatus *workitemtx.CrossSpaceStatusWriteInput,
) (workitembiz.Record, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if crossSpaceStatus != nil && !crossSpaceStatusWriteMatches(crossSpaceStatus, ctx, access, configRevision, recordID, input, dryRun) {
		return workitembiz.Record{}, crossSpaceSyncWriteDenied()
	}
	eventCause := automationtx.CauseFrom(ctx, tx, actor.TenantID())
	if err := access.requireVisible(ctx, recordID); err != nil {
		return workitembiz.Record{}, err
	}
	before, err := access.fullRecord(ctx, recordID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	if dryRun && input.previewOverlay != nil {
		applyPreviewOverlay(&before, input.previewOverlay)
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
		return workitembiz.Record{}, conflict("stale_config_revision", "项目配置已更新，请重新加载详情表单后再提交")
	}
	if input.workItemRevision == "" && before.Revision != input.Revision {
		return workitembiz.Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	command := automationActionFrom(ctx, actor)
	if input.assigneeResult != nil || (command != nil && command.Action.Kind == automationmodel.AutomationSetAssignees) {
		if err := requireAutomationAssignment(ctx, access, before, input, dryRun); err != nil {
			return workitembiz.Record{}, err
		}
	} else if (actor.IsApplication() && (input.Status != nil || input.TransitionValues != nil)) ||
		(command != nil && command.Action.Kind == automationTransitionStatus) {
		if err := requireAutomationStatusTransition(ctx, access, before, input, dryRun); err != nil {
			return workitembiz.Record{}, err
		}
	} else if command != nil && command.Action.Kind == automationSetDates {
		if err := requireAutomationDateUpdate(ctx, access, before, input, dryRun); err != nil {
			return workitembiz.Record{}, err
		}
	} else if automationExecutionForActor(ctx, actor) != nil {
		if err := requireAutomationFieldUpdate(ctx, access, before, input, dryRun); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if crossSpaceStatus != nil && (before.Status != crossSpaceStatus.FromStatus || before.WorkflowID != crossSpaceStatus.WorkflowID) {
		return workitembiz.Record{}, conflict("stale_cross_space_flow_status", "目标工作项当前状态已变化")
	}
	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	lockActionGroups := !dryRun || (input.batch && access.writing)
	if input.batch {
		if err := action.require(ctx, access, before, action.policy.BatchUpdate, lockActionGroups); err != nil {
			return workitembiz.Record{}, err
		}
	}
	ordinaryUpdate := input.Title != nil || input.Values != nil || input.scheduleProvided || input.AssigneeIDs != nil || input.assigneeResult != nil ||
		input.RoleAssignments != nil || len(input.RoleAppearanceOverrides) > 0 || input.BusinessLineID != nil
	if ordinaryUpdate {
		if err := action.require(ctx, access, before, action.policy.Update, lockActionGroups); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if input.Status != nil || input.TransitionValues != nil {
		if err := action.require(ctx, access, before, action.policy.Transition, lockActionGroups); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if err := requireRecordMutable(before); err != nil {
		return workitembiz.Record{}, err
	}
	if input.assigneeResult != nil {
		input.AssigneeIDs, err = automationAssigneeIDs(ctx, access, before, action.creatorMemberID, command, input.assigneeResult)
		if err != nil {
			return workitembiz.Record{}, err
		}
	}
	if input.batch && input.Status != nil {
		if before.HasNodeFlow {
			return workitembiz.Record{}, conflict("record_uses_node_flow", "节点流程的状态由节点操作更新")
		}
		if before.Status == *input.Status {
			return workitembiz.Record{}, conflict("record_already_in_status", "工作项已处于所选状态")
		}
	}
	if err := access.checkFieldWrites(ctx, before, input.Values); err != nil {
		return workitembiz.Record{}, err
	}
	if input.batch && dryRun && input.workItemRevision != "" {
		// A stale item is rejected as a whole, before its values are compared
		// with values that the caller has not seen.
		if err := access.requireWorkItemRevision(ctx, before.ID, input.workItemRevision); err != nil {
			return workitembiz.Record{}, err
		}
	}
	result := before
	var businessLineSpaceID, nextLineKey string
	businessLineChanged := input.BusinessLineID != nil && *input.BusinessLineID != before.BusinessLineID
	if businessLineChanged {
		result.BusinessLineID = *input.BusinessLineID
		if result.BusinessLineID != "" {
			businessLineSpaceID, nextLineKey, _, err = resolveRecordBusinessLine(ctx, tx, actor.TenantID(), projectID, result.BusinessLineID, !dryRun)
			if err != nil {
				return workitembiz.Record{}, err
			}
		}
	}
	if input.scheduleProvided {
		if !schedulesEqual(before.Schedule, input.Schedule) && s.planningHooks.PlanDeliverableAndSchedule.RequireRecordSchedulePublication != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.RequireRecordSchedulePublication(ctx, tx, actor, projectID, access.admin, access.writing, before); err != nil {
				return workitembiz.Record{}, err
			}
		}
		_, previousDue, _ := scheduleColumns(before.Schedule)
		_, due, _ := scheduleColumns(input.Schedule)
		if due != previousDue && s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue(ctx, tx, actor, projectID, access.admin, access.writing, before, due); err != nil {
				return workitembiz.Record{}, err
			}
		}
		result.Schedule = input.Schedule
	}
	if input.Title != nil {
		title, err := workitemmodel.NormalizeTitle(*input.Title)
		if err != nil {
			return workitembiz.Record{}, err
		}
		result.Title = title
	}
	if input.Status != nil {
		if !slices.ContainsFunc(before.Workflow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == *input.Status }) {
			return workitembiz.Record{}, invalid("unknown_status", "请选择当前工作项流程中的状态")
		}
		result.Status = *input.Status
	}
	if input.AssigneeIDs != nil {
		if input.activeMembers != nil {
			for _, id := range input.AssigneeIDs {
				if !input.activeMembers[id] {
					return workitembiz.Record{}, invalid("invalid_assignee", "执行人员必须是当前项目的成员")
				}
			}
		} else if err := validateAssignees(ctx, tx, actor.TenantID(), projectID, input.AssigneeIDs); err != nil {
			return workitembiz.Record{}, err
		}
		result.AssigneeIDs = input.AssigneeIDs
	}
	if input.RoleAssignments != nil {
		var retained map[string][]string
		if input.roleAssignmentPatchID != "" {
			retained = before.RoleAssignments
		}
		assignments, err := validateRecordRoleAssignments(ctx, tx, actor, projectID, before.RoleDefinitions, input.RoleAssignments, retained, input.roleAssignmentPatchID != "", true)
		if err != nil {
			return workitembiz.Record{}, err
		}
		result.RoleAssignments = assignments
		if id := input.roleAssignmentPatchID; id != "" {
			members := assignments[id]
			if slices.Equal(slices.Sorted(slices.Values(before.RoleAssignments[id])), members) {
				result.RoleAssignments = before.RoleAssignments
			} else {
				result.RoleAssignments = make(map[string][]string, len(before.RoleAssignments)+1)
				maps.Copy(result.RoleAssignments, before.RoleAssignments)
				if len(members) == 0 {
					delete(result.RoleAssignments, id)
				} else {
					result.RoleAssignments[id] = members
				}
			}
		}
	}
	activatedRoleIDs, deactivatedRoleIDs, err := applyRecordRoleAppearance(ctx, access, &result, input.RoleAppearanceOverrides)
	if err != nil {
		return workitembiz.Record{}, err
	}
	statusChanged := result.Status != before.Status
	archiveOnEnter := statusChanged && statusArchivesOnEnter(before.Workflow, result.Status)
	var form *configmodel.RecordTransitionForm
	if statusChanged {
		if before.HasNodeFlow {
			return workitembiz.Record{}, conflict("record_uses_node_flow", "节点流程的状态由节点操作更新")
		}
		form, err = authorizeRecordTransition(actor, before, result.Status)
		if err != nil {
			return workitembiz.Record{}, err
		}
		if actor.IsApplication() {
			if err := requireAutomationTransitionForm(ctx, access, configRevision, form, before); err != nil {
				return workitembiz.Record{}, err
			}
		}
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.Values); err != nil {
			return workitembiz.Record{}, err
		}
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.TransitionValues); err != nil {
			return workitembiz.Record{}, err
		}
		if archiveOnEnter {
			// Only a member can archive by a transition.
			if actor.IsApplication() || actor.IsSystem() {
				if err := action.require(ctx, access, before, action.policy.Archive, lockActionGroups); err != nil {
					return workitembiz.Record{}, err
				}
				return workitembiz.Record{}, recordLifecycleTopologyAuthorityRequired()
			}
			if err := action.requireArchive(ctx, access, before); err != nil {
				return workitembiz.Record{}, err
			}
		}
		if s.planningHooks.PlanDeliverableAndSchedule.CheckRecordTransitionPredecessors != nil &&
			(input.edits == nil || len(before.PredecessorIDs) > 0 || input.edits.activities[before.ID]) {
			cause, err := s.planningHooks.PlanDeliverableAndSchedule.CheckRecordTransitionPredecessors(ctx, tx, actor.TenantID(), projectID, before, result.Status, crossSpaceStatus != nil)
			if err != nil {
				return workitembiz.Record{}, err
			}
			eventCause = automationmodel.MergeCause(eventCause, automationmodel.Cause{ProjectID: cause.ProjectID, RunID: cause.RunID})
		}
	} else if input.TransitionValues != nil {
		return workitembiz.Record{}, invalid("unexpected_transition_values", "提交流转表单时须变更工作项状态")
	}
	// These conditions do not depend on the form, so they come before its values.
	// Otherwise a member fills in a form for a transition that cannot succeed.
	if statusChanged {
		collectCause := crossSpaceStatus != nil
		if enteredRecordDone(before, result) && s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPlanDeliverablesCompleted != nil &&
			(input.edits == nil || input.edits.tasks[before.ID]) {
			cause, err := s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPlanDeliverablesCompleted(ctx, tx, actor.TenantID(), projectID, before, collectCause)
			if err != nil {
				return workitembiz.Record{}, err
			}
			eventCause = automationmodel.MergeCause(eventCause, automationmodel.Cause{ProjectID: cause.ProjectID, RunID: cause.RunID})
		}
		var cause automationmodel.Cause
		if input.edits != nil {
			cause, err = input.edits.prerequisites[before.ID].result()
		} else {
			cause, err = checkCrossSpaceFlowPrerequisites(ctx, access, before.ID,
				crossspacemodel.CrossSpaceFlowTarget{FromStatusID: before.Status, ToStatusID: result.Status}, collectCause)
		}
		if err != nil {
			return workitembiz.Record{}, err
		}
		eventCause = automationmodel.MergeCause(eventCause, cause)
	}
	if archiveOnEnter {
		if err := access.checkArchive(ctx, result, nil); err != nil {
			return workitembiz.Record{}, err
		}
		archivedAt := recordArchiveTime()
		result.ArchivedAt = &archivedAt
	}
	values, historicalSubmission, err := prepareRecordValues(ctx, tx, actor.TenantID(), projectID, configRevision,
		access.memberID(), before, input, form, input.removedDeliverableLinks, access.projectDefinitions)
	if err != nil {
		return workitembiz.Record{}, access.describeFieldError(ctx, before, form, err)
	}
	result.Values = values
	assigneesChanged := !slices.Equal(before.AssigneeIDs, result.AssigneeIDs)
	if assigneesChanged {
		var taskAssigneesChanged bool
		if input.recordType != nil {
			taskAssigneesChanged = input.recordType.IsTask
		} else if err := tx.QueryRowContext(ctx, `SELECT is_task FROM entity_types WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
			actor.TenantID(), projectID, result.TypeID).Scan(&taskAssigneesChanged); err != nil {
			return workitembiz.Record{}, err
		}
		if taskAssigneesChanged && s.planningHooks.PlanDeliverableAndSchedule.RequireRecordSchedulePublication != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.RequireRecordSchedulePublication(ctx, tx, actor, projectID, access.admin, access.writing, before); err != nil {
				return workitembiz.Record{}, err
			}
		}
	}
	scheduleChanged := !schedulesEqual(result.Schedule, before.Schedule)
	titleChanged := result.Title != before.Title
	changedIDs := changedRecordFields(before.Values, result.Values)
	if input.sharedProjectLock && len(changedIDs) > 0 {
		if err := fenceRelatedFieldAudience(ctx, access); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if s.planningHooks.PlanDeliverableAndSchedule.RequireDeliverableFieldPublication != nil {
		if err := s.planningHooks.PlanDeliverableAndSchedule.RequireDeliverableFieldPublication(ctx, tx, actor, projectID, access.admin, access.writing, configRevision, before, changedIDs); err != nil {
			return workitembiz.Record{}, err
		}
	}
	fieldsChanged := titleChanged || len(changedIDs) > 0
	changedRoleIDs := changedRecordRoles(before.RoleAssignments, result.RoleAssignments)
	roleAppearanceChanged := len(activatedRoleIDs)+len(deactivatedRoleIDs) > 0
	if input.batch {
		if input.Status == nil && input.edits == nil {
			if err := access.checkBatchAttachmentChanges(ctx, result, changedIDs); err != nil {
				return workitembiz.Record{}, err
			}
		}
		if dryRun && input.edits == nil && (input.recordType == nil || !action.projectVisible) {
			if err := access.checkProspectiveRecordAudience(ctx, result); err != nil {
				return result, err
			}
		}
	} else if dryRun && automationExecutionForActor(ctx, actor) != nil {
		if err := access.checkAutomationRecordAudience(ctx, result); err != nil {
			return workitembiz.Record{}, err
		}
	} else if dryRun {
		if err := access.checkProspectiveRecordAudience(ctx, result); err != nil {
			return workitembiz.Record{}, err
		}
	}
	var plannedNodeAssignees map[string][]string
	if before.HasNodeFlow && !input.preserveNodeAssignees && (len(changedIDs) > 0 || businessLineChanged || roleAppearanceChanged || len(changedRoleIDs) > 0) {
		var previousLineKey string
		if businessLineChanged && before.BusinessLineID != "" {
			previousLineKey, err = readHistoricalRecordBusinessLineRoutingKey(ctx, tx, actor.TenantID(), projectID, before.ID)
			if err != nil {
				return workitembiz.Record{}, err
			}
		}
		plannedNodeAssignees, err = planRecordNodeAssigneeRefills(ctx, access, before, result, previousLineKey, nextLineKey)
		if err != nil {
			return workitembiz.Record{}, err
		}
		if input.sharedProjectLock && len(plannedNodeAssignees) > 0 {
			// Assigning nodes can append several follower notification batches.
			return workitembiz.Record{}, errFieldsRequireExclusiveProject
		}
	}
	if input.workItemRevision != "" {
		if err := access.requireWorkItemRevision(ctx, before.ID, input.workItemRevision); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if dryRun {
		if input.batch {
			if input.Status != nil {
				if err := recordAttachmentChanges(ctx, tx, actor, projectID, result, changedIDs, true, input.batchTransitionAttachmentClaims, input.edits); err != nil {
					return workitembiz.Record{}, err
				}
			}
			return result, nil
		}
		return access.projectRecord(ctx, result)
	}
	if !statusChanged && !assigneesChanged && !fieldsChanged && !scheduleChanged && !businessLineChanged && !roleAppearanceChanged && len(changedRoleIDs) == 0 {
		if input.batch {
			return result, nil
		}
		return access.projectRecord(ctx, result)
	}
	attributes, err := json.Marshal(result.Values)
	if err != nil {
		return workitembiz.Record{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	var inactiveRoleIDs any
	if roleAppearanceChanged {
		inactiveRoleIDs, err = recordInactiveRoleIDsColumn(result.InactiveRoleIDs())
		if err != nil {
			return workitembiz.Record{}, err
		}
	}
	startDate, dueDate, estimateMinutes := scheduleColumns(result.Schedule)
	result.Revision, err = (recordCommandWriter{effects: s.recordWrites}).UpdateRecordTx(ctx, tx, workitemmodel.UpdateRecordRow{
		TenantID: actor.TenantID(), ProjectID: projectID, RecordID: recordID, Status: result.Status, Title: result.Title,
		Attributes: string(attributes), Revision: before.Revision,
		PlannedStartDate: startDate, PlannedDueDate: dueDate, EstimateMinutes: estimateMinutes,
		BusinessLineChanged: businessLineChanged, BusinessLineID: result.BusinessLineID, BusinessLineSpaceID: businessLineSpaceID,
		RoleAppearanceChanged: roleAppearanceChanged, InactiveRoleIDs: inactiveRoleIDs, ArchivedAt: result.ArchivedAt,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return workitembiz.Record{}, err
	}
	if err := s.syncRecordSearchText(ctx, tx, actor.TenantID(), projectID, result, titleChanged, changedIDs); err != nil {
		return workitembiz.Record{}, err
	}
	if err := recordAttachmentChanges(ctx, tx, actor, projectID, result, changedIDs, false, nil, input.edits); err != nil {
		return workitembiz.Record{}, err
	}
	if assigneesChanged {
		if err := (recordAssignmentWriter{}).ReplaceRecordAssigneesTx(ctx, tx, actor.TenantID(), projectID, recordID, result.AssigneeIDs); err != nil {
			return workitembiz.Record{}, err
		}
	}
	var revokedAttempts []recordNodeAttemptRef
	if len(changedRoleIDs) > 0 {
		revokedAttempts, err = invalidateRecordNodeRoleVotes(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, recordID, before.RoleAssignments, result.RoleAssignments)
		if err != nil {
			return workitembiz.Record{}, err
		}
		assignments := result.RoleAssignments
		if id := input.roleAssignmentPatchID; id != "" {
			assignments = map[string][]string{id: result.RoleAssignments[id]}
		}
		if err := (recordAssignmentWriter{}).ReplaceRecordRoleAssignmentsTx(ctx, tx, actor.TenantID(), projectID, recordID, input.roleAssignmentPatchID, assignments); err != nil {
			return workitembiz.Record{}, err
		}
	}
	ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), eventCause)
	rows := writtenRecord(projectID, result)
	if scheduleChanged {
		scheduleData := map[string]any{"previousSchedule": before.Schedule, "schedule": result.Schedule}
		if input.ImportID != "" {
			scheduleData["origin"] = "import"
			scheduleData["importId"] = input.ImportID
		}
		if err := s.appendProjectEvent(ctx, tx, actor, projectID, "work_item.schedule_changed", recordResource(result),
			scheduleData); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if businessLineChanged {
		data := map[string]any{"previousBusinessLineId": nil, "businessLineId": nil}
		if before.BusinessLineID != "" {
			data["previousBusinessLineId"] = before.BusinessLineID
		}
		if result.BusinessLineID != "" {
			data["businessLineId"] = result.BusinessLineID
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, recordBusinessLineEvent, recordResource(result), data, nil, nil, rows); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if fieldsChanged {
		updatedData := map[string]any{"titleChanged": titleChanged, "fieldIds": changedIDs}
		if input.ImportID != "" {
			updatedData["origin"] = "import"
			updatedData["importId"] = input.ImportID
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.updated", recordResource(result),
			updatedData, recordContentChanges(before, result, changedIDs), nil, rows); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if assigneesChanged {
		assigneesData := map[string]any{"previousAssigneeIds": before.AssigneeIDs, "assigneeIds": result.AssigneeIDs}
		if input.ImportID != "" {
			assigneesData["origin"] = "import"
			assigneesData["importId"] = input.ImportID
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, recordAssigneesChangedEvent, recordResource(result), assigneesData, nil, nil, rows); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if len(changedRoleIDs) > 0 {
		if err := s.appendRecordRolesChangedFrom(ctx, tx, actor, projectID, before, result, changedRoleIDs); err != nil {
			return workitembiz.Record{}, err
		}
		if err := s.appendRecordNodeConfirmationsRevoked(ctx, tx, actor, projectID, result, revokedAttempts); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if roleAppearanceChanged {
		if err := s.appendRecordRoleAppearanceChanged(ctx, tx, actor, projectID, result, activatedRoleIDs, deactivatedRoleIDs); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if statusChanged {
		toCategory := statusCategory(result.Workflow, result.Status)
		var audit workitemtx.CrossSpaceEventAudit
		if crossSpaceStatus != nil {
			audit = crossSpaceStatusAuditFor(crossSpaceStatus, toCategory, result.ArchivedAt, archiveOnEnter, eventCause)
		}
		statusData := map[string]any{"previousStatus": before.Status, "status": result.Status}
		if toCategory != "" {
			statusData["statusCategory"] = toCategory
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.status_changed", recordResource(result),
			statusData, historicalSubmission, audit, rows); err != nil {
			return workitembiz.Record{}, err
		}
		if archiveOnEnter {
			if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.archived", recordResource(result),
				map[string]time.Time{"archivedAt": *result.ArchivedAt}, nil, audit, rows); err != nil {
				return workitembiz.Record{}, err
			}
		}
	}
	if len(plannedNodeAssignees) > 0 {
		refills, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID(), projectID, result.ID, plannedNodeAssignees)
		if err != nil {
			return workitembiz.Record{}, err
		}
		if err := s.appendRecordNodeAssigneeRefillEvents(ctx, tx, actor, projectID, result, refills); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if !input.deferRecordAudienceCheck && input.edits == nil {
		if err := access.requireRecordAudienceAfterWrite(ctx, result.ID); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if statusChanged {
		wakeActor := actor
		collectCause, internal := false, false
		var inherited completedRecordCause
		if crossSpaceStatus != nil {
			wakeActor = workitembiz.Actor{SystemTenantID: actor.TenantID()}
			collectCause, internal = true, true
			inherited = completedRecordCause{tx: tx, tenantID: actor.TenantID(), projectID: projectID, recordID: result.ID, cause: eventCause}
		}
		if s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask(ctx, tx, wakeActor, projectID, before, result, collectCause, internal); err != nil {
				return workitembiz.Record{}, err
			}
		}
		if enteredRecordDone(before, result) {
			changed, err := s.reconcileDeliverableNodesWithCauseEvidence(ctx, tx, wakeActor, projectID,
				deliverableCauseEvidence{collectPrerequisiteCauses: collectCause, inherited: inherited}, result.ID)
			if err != nil {
				return workitembiz.Record{}, err
			}
			if len(changed) != 0 {
				result, err = findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, result.ID)
				if err != nil {
					return workitembiz.Record{}, err
				}
			}
		}
	}
	if input.batch {
		return result, nil
	}
	return access.projectRecord(ctx, result)
}

// --- RecordPipeline implementation ---
type recordPipelineAdapter struct {
	service *Service
}

func recordAccessFromContext(tx *sql.Tx, ctxAccess workitemmodel.AccessContext) recordAccess {
	access := newRecordAccess(tx, ctxAccess.Actor, ctxAccess.ProjectID)
	access.admin = ctxAccess.Admin
	access.projectEditor = ctxAccess.ProjectEditor
	access.writing = ctxAccess.Writing
	return access
}

func creationOptionsFromRequest(req workitemmodel.CreateRecordTxRequest) recordCreationOptions {
	opts := recordCreationOptions{
		importID:                 req.ImportID,
		initialValues:            req.InitialValues,
		taskTemplateBaseDuration: req.TaskTemplateBaseDuration,
		taskTemplateNewParent:    req.TaskTemplateNewParent,
		deliverableBudget:        req.DeliverableBudget,
	}
	if att := req.CrossSpaceViewAttachment; att != nil {
		opts.crossSpaceViewAttachment = &resolvedCrossSpaceViewAttachment{
			link:             att.Link,
			viewID:           att.ViewID,
			relationRevision: att.RelationRevision,
			filter:           att.Filter,
			workflowIDs:      att.WorkflowIDs,
		}
	}
	return opts
}

func (a recordPipelineAdapter) NormalizeCreateInput(actor workitembiz.Actor, projectID string, input workitembiz.CreateWorkItemInput) (workitembiz.CreateWorkItemInput, error) {
	return a.service.normalizeCreateRecordInput(actor, projectID, input)
}

func (a recordPipelineAdapter) CreateRecordTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest) (workitembiz.Record, error) {
	access := recordAccessFromContext(tx, req.Access)
	return a.service.createRecordInTransaction(ctx, tx, access, req.Access.Actor, req.Access.ProjectID, req.ConfigRevision, req.Input, creationOptionsFromRequest(req))
}

func (a recordPipelineAdapter) CreateRecordWithPipelineTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, datePlan workitemmodel.DateRulePlan, dateRuleProjectsLocked bool) (workitembiz.Record, string, error) {
	access := recordAccessFromContext(tx, req.Access)
	return a.service.runRecordCreation(ctx, access, req.ConfigRevision, req.Input, creationOptionsFromRequest(req), datePlan, dateRuleProjectsLocked)
}

func (a recordPipelineAdapter) PrepareRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, write bool) (workitemmodel.PreparedRecordCreation, error) {
	access := recordAccessFromContext(tx, req.Access)
	creation, err := a.service.prepareRecordCreation(ctx, tx, access, req.Access.Actor, req.Access.ProjectID, req.ConfigRevision, req.Input, creationOptionsFromRequest(req), write)
	if err != nil {
		return workitemmodel.PreparedRecordCreation{}, err
	}
	var nodeFlow *configmodel.ProjectNodeFlow
	if creation.flow != nil {
		nodeFlow = creation.flow.NodeFlow
	}
	return workitemmodel.PreparedRecordCreation{
		Record:           creation.Record,
		IsTask:           creation.isTask,
		ConfigRevision:   creation.configRevision,
		NodeFlow:         nodeFlow,
		TaskDeliverables: creation.taskDeliverables,
		Handle:           creation,
	}, nil
}

func (a recordPipelineAdapter) StagePreparedRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, prepared workitemmodel.PreparedRecordCreation, stageInitialLinks bool) (workitemmodel.StagedRecordCreation, error) {
	creation, ok := prepared.Handle.(recordCreation)
	if !ok {
		return workitemmodel.StagedRecordCreation{}, errors.New("invalid prepared record creation handle")
	}
	access := recordAccessFromContext(tx, req.Access)
	staged, err := a.service.stagePreparedRecordCreation(ctx, tx, access, req.Access.Actor, req.Access.ProjectID, req.ConfigRevision, req.Input, creationOptionsFromRequest(req), creation)
	if err != nil {
		return workitemmodel.StagedRecordCreation{}, err
	}
	var links []workitemmodel.LinkEvent
	if stageInitialLinks {
		links, err = a.service.stageInitialRecordLinks(ctx, access, req.ConfigRevision, staged, req.Input.InitialLinks)
		if err != nil {
			return workitemmodel.StagedRecordCreation{}, err
		}
	}
	return workitemmodel.StagedRecordCreation{
		Record:         staged.Record,
		IsTask:         staged.isTask,
		ConfigRevision: staged.configRevision,
		InitialLinks:   links,
		Handle:         staged,
	}, nil
}

func (a recordPipelineAdapter) StageRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, stageInitialLinks bool) (workitemmodel.StagedRecordCreation, error) {
	access := recordAccessFromContext(tx, req.Access)
	var staged recordCreation
	var links []workitemmodel.LinkEvent
	var err error
	if stageInitialLinks {
		staged, links, err = a.service.stageRecordWithInitialLinks(ctx, tx, access, req.Access.Actor, req.Access.ProjectID, req.ConfigRevision, req.Input, creationOptionsFromRequest(req))
	} else {
		staged, err = a.service.stageRecordCreation(ctx, tx, access, req.Access.Actor, req.Access.ProjectID, req.ConfigRevision, req.Input, creationOptionsFromRequest(req))
	}
	if err != nil {
		return workitemmodel.StagedRecordCreation{}, err
	}
	return workitemmodel.StagedRecordCreation{
		Record:         staged.Record,
		IsTask:         staged.isTask,
		ConfigRevision: staged.configRevision,
		InitialLinks:   links,
		Handle:         staged,
	}, nil
}

func (a recordPipelineAdapter) FinishRecordCreationTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, staged workitemmodel.StagedRecordCreation, withInitialLinks bool) error {
	creation, ok := staged.Handle.(recordCreation)
	if !ok {
		return errors.New("invalid staged record creation handle")
	}
	if staged.DeliverableBudget != nil {
		creation.deliverableBudget = staged.DeliverableBudget
	}
	access := recordAccessFromContext(tx, accessCtx)
	if withInitialLinks {
		return a.service.finishRecordWithInitialLinks(ctx, access, creation, staged.InitialLinks)
	}
	return a.service.finishRecordCreation(ctx, access, creation, staged.InitialLinks)
}

func (a recordPipelineAdapter) UpdateRecordTx(ctx context.Context, tx *sql.Tx, req workitemtx.UpdateRecordTxRequest) (workitembiz.Record, error) {
	access := recordAccessFromContext(tx, req.Access)
	validRev := req.Input.Revision > 0 || req.Input.WorkItemRevision.Valid()
	update, err := normalizeRecordUpdateInput(req.Access.Actor, req.Input, validRev)
	if err != nil {
		return workitembiz.Record{}, err
	}
	return a.service.updateRecordInTransaction(ctx, access, req.ConfigRevision, req.RecordID, update, req.DryRun)
}

func (a recordPipelineAdapter) ProjectRecordReplayTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, receipt workitembiz.Record, useActiveRecord bool, selectorFieldID string) (workitembiz.Record, error) {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.projectRecordReplay(ctx, tx, access, accessCtx.Actor.TenantID(), accessCtx.ProjectID, receipt, useActiveRecord, selectorFieldID)
}

func (a recordPipelineAdapter) RecordReceipt(projected workitembiz.Record, attributes map[string]json.RawMessage) workitembiz.Record {
	return recordReceipt(projected, attributes)
}

func (a recordPipelineAdapter) CheckTaskTemplateBusinessLineDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, expected *int64) error {
	return checkTaskTemplateBusinessLineDirectory(ctx, tx, tenantID, projectID, expected)
}

func (a recordPipelineAdapter) ResolveProjectCreateBusinessLineRoutingKeyTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, configRevision int64, values map[string]json.RawMessage, lineID string, skipDefault bool, expectedRevision *int64, write bool) (string, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, configRevision)
	if err != nil {
		return "", err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return "", err
	}
	selection, err := resolveProjectCreateBusinessLine(ctx, tx, tenantID, projectID, kind.BusinessLineForm, values, createBusinessLineChoice{
		lineID: lineID, skipDefault: skipDefault, expectedRevision: expectedRevision,
	}, write)
	if err != nil {
		return "", err
	}
	return selection.routingKey, nil
}

func (a recordPipelineAdapter) DeleteTrimmedDeliverableTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, recordID string) error {
	access := recordAccessFromContext(tx, accessCtx)
	child, err := findFullRecordIncludingArchived(ctx, tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	if err := a.service.checkRecordRecycleChange(ctx, access, child, recordDeleteAction, nil, nil); err != nil {
		return err
	}
	_, err = a.service.writeRecordDeleted(ctx, access, child)
	return err
}

func (a recordPipelineAdapter) PrepareRecordValuesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64, memberID string, before workitembiz.Record, input workitemtx.UpdateRecordTxInput, form *configmodel.RecordTransitionForm, removedLinks []workitembiz.Link) (map[string]json.RawMessage, []RecordHistoryChange, error) {
	return prepareRecordValues(ctx, tx, tenantID, projectID, revision, memberID, before, recordUpdate{
		UpdateRecordTxInput:     input,
		removedDeliverableLinks: removedLinks,
	}, form, removedLinks, nil)
}

func (a recordPipelineAdapter) ProjectNodeFlowForAccessTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, record workitembiz.Record, flow workitemmodel.RecordFlowSnapshot, state workitemmodel.RecordNodeState) (workitembiz.RecordNodeFlow, error) {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.projectNodeFlowForAccess(ctx, access, record, flow, state)
}

func (a recordPipelineAdapter) ProjectRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, record workitembiz.Record, flow workitemmodel.RecordFlowSnapshot, result *workitembiz.RecordNodeFlow) error {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.projectRecordNodeAssignees(ctx, access, record, flow, result)
}

func (a recordPipelineAdapter) ReconcileDeliverableAutomaticNodesTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, recordIDs ...string) (map[string]bool, error) {
	return a.service.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, recordIDs...)
}

func (a recordPipelineAdapter) ReconcileDeliverableNodesWithCauseEvidenceTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, evidence workitemmodel.DeliverableCauseEvidence, recordIDs ...string) (map[string]bool, error) {
	var inherited completedRecordCause
	if evidence.InheritedRecordID != "" {
		inherited = completedRecordCause{
			tx:        tx,
			tenantID:  actor.TenantID(),
			projectID: projectID,
			recordID:  evidence.InheritedRecordID,
			cause:     automationmodel.Cause{ProjectID: evidence.InheritedCause.ProjectID, RunID: evidence.InheritedCause.RunID},
		}
	}
	return a.service.reconcileDeliverableNodesWithCauseEvidence(ctx, tx, actor, projectID, deliverableCauseEvidence{
		collectPrerequisiteCauses: evidence.CollectPrerequisiteCauses,
		inherited:                 inherited,
	}, recordIDs...)
}

func (a recordPipelineAdapter) InsertInitialRecordLinksTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, links []workitembiz.Link, newRecords map[string]struct{}, newParentID string, publicationRevision int64) ([]workitemmodel.LinkEvent, error) {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.insertInitialRecordLinks(ctx, access, links, newRecords, newParentID, publicationRevision)
}

func (a recordPipelineAdapter) InsertRecordLinkWithEventTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, link workitemmodel.LinkEvent) error {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.insertRecordLinkWithEvent(ctx, access, link)
}

func (a recordPipelineAdapter) DeleteAuthorizedLinkTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, link workitembiz.Link, revision int64) error {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.deleteAuthorizedLinkInTransaction(ctx, access, link, revision)
}

func (a recordPipelineAdapter) ValidateLinkTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, link workitembiz.Link, creating bool) (configmodel.Relation, error) {
	access := recordAccessFromContext(tx, accessCtx)
	return validateLink(ctx, access, link, creating)
}

func (a recordPipelineAdapter) ValidateLinkDefinitionTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, link workitembiz.Link, creating bool) (workitemmodel.LinkEvent, error) {
	access := recordAccessFromContext(tx, accessCtx)
	return validateLinkDefinition(ctx, access, link, creating)
}

func (a recordPipelineAdapter) WriteRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, record *workitembiz.Record, nodeID string, before, members []string, state *workitemmodel.RecordNodeState, current int, phase string) error {
	access := recordAccessFromContext(tx, accessCtx)
	return a.service.writeRecordNodeAssignees(ctx, access, record, nodeID, before, members, state, current, phase)
}

func (a recordPipelineAdapter) LoadWorkItemRevisionsTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, recordIDs []string, activeOnly bool) (map[string]workitembiz.WorkItemRevision, error) {
	access := recordAccessFromContext(tx, accessCtx)
	lifecycle := authzsql.NotDeleted
	if activeOnly {
		lifecycle = authzsql.Active
	}
	return access.loadWorkItemRevisions(ctx, recordIDs, lifecycle)
}

func (a recordPipelineAdapter) RequireWorkItemRevisionTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, recordID string, expected workitembiz.WorkItemRevision) error {
	access := recordAccessFromContext(tx, accessCtx)
	return access.requireWorkItemRevision(ctx, recordID, expected)
}

func (a recordPipelineAdapter) ProjectRecordsTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, records []workitembiz.Record) error {
	access := recordAccessFromContext(tx, accessCtx)
	return access.projectRecords(ctx, records)
}

func (a recordPipelineAdapter) RequireRecordAudienceAfterWriteTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, recordID string) error {
	access := recordAccessFromContext(tx, accessCtx)
	return access.requireRecordAudienceAfterWrite(ctx, recordID)
}

func (a recordPipelineAdapter) CheckExpectedRoleDefaultsRevisionTx(ctx context.Context, tx *sql.Tx, accessCtx workitemmodel.AccessContext, expected *int64) error {
	access := recordAccessFromContext(tx, accessCtx)
	return access.checkExpectedRoleDefaultsRevision(ctx, expected)
}

// --- Built-in project template sample seeder (wired directly to definition) ---
type projectSampleRecord struct {
	key   string
	input workitembiz.CreateWorkItemInput
}

type projectTemplateSample struct {
	records []projectSampleRecord
	links   []workitembiz.CreateLinkInput
}

var builtinProjectSamples = map[string]func() projectTemplateSample{
	"software": softwareTemplateSamples,
	"content":  contentTemplateSamples,
}

// TemplateSampleSeeder returns a configmodel.TemplateSampleSeeder backed
// directly by this workitem Service.
func (s *Service) TemplateSampleSeeder() configmodeltx.TemplateSampleSeeder {
	return func(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, projectID string, revision int64, templateID string) error {
		return s.SeedProjectTemplateSamplesTx(ctx, tx, workitembiz.Actor{
			Subject:   actor.Subject,
			Bearer:    actor.Bearer,
			RequestID: actor.RequestID,
		}, projectID, revision, templateID)
	}
}

// SeedProjectTemplateSamplesTx creates built-in sample work items and links
// inside the caller's project creation transaction.
func (s *Service) SeedProjectTemplateSamplesTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, revision int64, templateID string) error {
	factory := builtinProjectSamples[templateID]
	if factory == nil {
		return invalid("sample_data_unavailable", "此模板没有示例数据")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	sample := factory()
	recordIDs := make(map[string]string, len(sample.records))
	seeds := make([]string, 0, len(sample.records))
	for _, record := range sample.records {
		input := record.input
		if input.OwnerID != "" {
			var exists bool
			input.OwnerID, exists = recordIDs[input.OwnerID]
			if !exists {
				return fmt.Errorf("sample record %q has an unresolved parent", record.key)
			}
		}
		created, err := s.createRecordInTransaction(ctx, tx, access, actor, projectID, revision, input, recordCreationOptions{initialValues: input.Values})
		if err != nil {
			return err
		}
		recordIDs[record.key] = created.ID
		seeds = append(seeds, created.ID)
	}
	for _, link := range sample.links {
		link.SourceID, link.TargetID = recordIDs[link.SourceID], recordIDs[link.TargetID]
		edge := workitembiz.Link{RelationID: link.RelationID, SourceID: link.SourceID, TargetID: link.TargetID}
		if err := access.requireRecordVisibility(ctx, edge.SourceID, true); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, edge.TargetID, true); err != nil {
			return err
		}
		checked, err := validateLinkDefinition(ctx, access, edge, true)
		if err != nil {
			return err
		}
		if err := s.insertRecordLinkWithEvent(ctx, access, checked); err != nil {
			return err
		}
	}
	_, err = s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, seeds...)
	return err
}

func softwareTemplateSamples() projectTemplateSample {
	return projectTemplateSample{
		records: []projectSampleRecord{
			{key: "iteration", input: workitembiz.CreateWorkItemInput{TypeID: "iteration", Title: "示例 · 工作台体验迭代",
				Values: map[string]json.RawMessage{"iteration_goal": json.RawMessage(`"让成员更容易找到自己的工作项"`)}}},
			{key: "requirement", input: workitembiz.CreateWorkItemInput{TypeID: "requirement", Title: "示例 · 为待办列表增加状态筛选",
				Values: map[string]json.RawMessage{"requirement_priority": json.RawMessage(`"normal"`),
					"requirement_acceptance": json.RawMessage(`"按待处理、进行中和已完成筛选，清除筛选可恢复原列表。"`)}}},
			{key: "bug", input: workitembiz.CreateWorkItemInput{TypeID: "bug", Title: "示例 · 清除筛选后状态列未恢复",
				Values: map[string]json.RawMessage{"bug_severity": json.RawMessage(`"minor"`),
					"bug_steps": json.RawMessage(`"打开待办列表，选择进行中，再清除筛选，检查状态列。"`)}}},
			{key: "development", input: workitembiz.CreateWorkItemInput{TypeID: "task", OwnerID: "requirement", Title: "示例 · 实现状态筛选",
				Values: map[string]json.RawMessage{"task_estimate": json.RawMessage(`4`)}}},
			{key: "testing", input: workitembiz.CreateWorkItemInput{TypeID: "task", OwnerID: "requirement", Title: "示例 · 验收筛选与清除流程",
				Values: map[string]json.RawMessage{"task_estimate": json.RawMessage(`2`)}}},
		},
		links: []workitembiz.CreateLinkInput{
			{RelationID: "iteration_requirement", SourceID: "iteration", TargetID: "requirement"},
			{RelationID: "requirement_bug", SourceID: "requirement", TargetID: "bug"},
		},
	}
}

func contentTemplateSamples() projectTemplateSample {
	return projectTemplateSample{
		records: []projectSampleRecord{
			{key: "shot", input: workitembiz.CreateWorkItemInput{TypeID: "shot", Title: "示例 · 旅人点亮油灯",
				Values: map[string]json.RawMessage{"shot_code": json.RawMessage(`"SAMPLE-010"`), "shot_frames": json.RawMessage(`120`)}}},
			{key: "character", input: workitembiz.CreateWorkItemInput{TypeID: "asset", Title: "示例 · 旅人",
				Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)}}},
			{key: "prop", input: workitembiz.CreateWorkItemInput{TypeID: "asset", Title: "示例 · 油灯",
				Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"prop"`)}}},
			{key: "animation", input: workitembiz.CreateWorkItemInput{TypeID: "task", OwnerID: "shot", Title: "示例 · 制作点灯动作",
				Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"animation"`)}}},
			{key: "compositing", input: workitembiz.CreateWorkItemInput{TypeID: "task", OwnerID: "shot", Title: "示例 · 合成灯光与阴影",
				Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"compositing"`)}}},
		},
		links: []workitembiz.CreateLinkInput{
			{RelationID: "cast", SourceID: "shot", TargetID: "character"},
			{RelationID: "props", SourceID: "shot", TargetID: "prop"},
		},
	}
}

func addEventWorkflows(data map[string]any, previous, current string) {
	if previous != "" {
		data["previousWorkflowId"] = previous
	}
	if current != "" {
		data["workflowId"] = current
	}
}
