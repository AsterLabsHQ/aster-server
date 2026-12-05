package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

func normalizeCreateRecordInput(principal Principal, projectID string, input CreateRecordInput) (CreateRecordInput, error) {
	if principal.IsApplication() && (input.AssigneeIDs != nil || input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil) {
		return CreateRecordInput{}, applicationOperationForbidden()
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return CreateRecordInput{}, invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	if err := validateExpectedRoleDefaultsRevision(input.ExpectedRoleDefaultsRevision); err != nil {
		return CreateRecordInput{}, err
	}
	if input.ExpectedCrossSpaceFieldBindingsRevision != nil && *input.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return CreateRecordInput{}, invalid("invalid_revision", "预期跨空间关联字段绑定修订号须为非负整数")
	}
	title, err := normalizeTitle(input.Title)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.Title = title
	if input.Values == nil {
		input.Values = make(map[string]json.RawMessage)
	}
	members, err := normalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.AssigneeIDs = members
	if input.BusinessLineID != "" && !configIdentifier.MatchString(input.BusinessLineID) {
		return CreateRecordInput{}, invalid("invalid_business_line", "业务线标识无效")
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected < 0 {
		return CreateRecordInput{}, invalid("invalid_revision", "预期业务线目录修订号须为非负整数")
	}
	if input.SkipBusinessLineDefault && input.BusinessLineID != "" {
		return CreateRecordInput{}, invalid("invalid_business_line_default_choice", "业务线选择与跳过默认值须择一提交")
	}
	if input.WorkflowID != "" && !configIdentifier.MatchString(input.WorkflowID) {
		return CreateRecordInput{}, invalid("invalid_workflow", "流程标识无效")
	}
	if input.ExpectedWorkflowID != nil && (input.WorkflowID != "" || !configIdentifier.MatchString(*input.ExpectedWorkflowID)) {
		return CreateRecordInput{}, invalid("invalid_expected_workflow", "预期工作流须使用有效标识，且仅适用于自动选择")
	}
	input.RoleAssignments, err = normalizeRecordRoles(input.RoleAssignments)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.Schedule, err = normalizeSchedule(input.Schedule)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.TaskTemplate, err = normalizeCreateRecordTaskTemplate(principal, input.TaskTemplate)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.InitialLinks, err = normalizeCreateRecordInitialLinks(input.InitialLinks)
	if err != nil {
		return CreateRecordInput{}, err
	}
	input.CrossSpaceFieldValues, err = normalizeCrossSpaceFieldValues(projectID, input.CrossSpaceFieldValues)
	if err != nil {
		return CreateRecordInput{}, err
	}
	return input, nil
}

func (s *Store) CreateRecord(ctx context.Context, principal Principal, projectID string, input CreateRecordInput, key string) (Record, error) {
	return s.createRecordCommand(ctx, principal, projectID, input, key, false)
}

func (s *Store) CreateWorkItem(ctx context.Context, principal Principal, projectID string, input CreateRecordInput, key string) (Record, error) {
	return s.createRecordCommand(ctx, principal, projectID, input, key, true)
}

func (s *Store) createRecordCommand(ctx context.Context, principal Principal, projectID string, input CreateRecordInput, key string, public bool) (Record, error) {
	if len(key) > 128 {
		return Record{}, invalid("invalid_idempotency_key", "幂等键最多 128 字节")
	}
	var err error
	input, err = normalizeCreateRecordInput(principal, projectID, input)
	if err != nil {
		return Record{}, err
	}
	var viewAnchorProject string
	if guard := input.CrossSpaceRelatedView; guard != nil {
		if err := guard.ValidateForProject(projectID); err != nil {
			return Record{}, err
		}
		if key == "" {
			return Record{}, invalid("invalid_idempotency_key", "从跨空间关联视图新建工作项须提供幂等键")
		}
		if input.ExpectedConfigRevision == nil {
			return Record{}, invalid("invalid_revision", "从跨空间关联视图新建工作项须提供目标项目配置修订号")
		}
		viewAnchorProject = guard.AnchorProjectID
	}
	guardedInitialLinks := slices.ContainsFunc(input.InitialLinks, func(link CreateRecordInitialLink) bool { return link.ViewID != "" })
	if guardedInitialLinks && input.ExpectedConfigRevision == nil {
		return Record{}, invalid("invalid_revision", "从关联视图创建工作项须指定预期项目配置修订号")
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
		payload.TaskTemplate, err = normalizeCreateRecordTaskTemplate(principal, &template)
		if err != nil {
			return Record{}, err
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Record{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	digest := sha256.Sum256(body)
	var result Record
	dateRules := s.planCreateRecordDateRules(ctx, principal, projectID, input, key)
	err = s.writeRecordWithCrossSpaceProjects(ctx, principal, projectID, input.CrossSpaceFieldValues, viewAnchorProject, dateRules.projects, func(tx *sql.Tx, configRevision int64, targetsLocked, dateRuleProjectsLocked bool) error {
		access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return err
		}
		if (public || guardedInitialLinks || input.CrossSpaceRelatedView != nil) && principal.IsApplication() {
			if err := appInstallationAccess(ctx, tx, principal, ApplicationScopeWorkItemsRead, public); err != nil {
				return err
			}
		}
		if key != "" {
			identityColumn, identity := createRecordIdempotencyIdentity(principal)
			var previousHash, previousResponse []byte
			err := tx.QueryRowContext(ctx, `SELECT request_hash, response FROM idempotency_keys
				WHERE tenant_id = $1 AND project_id = $2 AND `+identityColumn+` = $3 AND operation = 'create_record' AND key = $4`,
				principal.TenantID, projectID, identity, key).Scan(&previousHash, &previousResponse)
			if err == nil {
				var previous createRecordReceipt
				if err := json.Unmarshal(previousResponse, &previous); err != nil {
					return err
				}
				result, err = projectRecordReplay(ctx, tx, access, principal.TenantID, projectID, previous.Record, false, previous.TaskTemplateSelectorFieldID)
				if err != nil {
					return err
				}
				if !bytes.Equal(previousHash, digest[:]) {
					return conflict("idempotency_conflict", "该幂等键已用于不同的请求")
				}
				if public && !previous.WorkItemRevision.Valid() {
					return errors.New("create work item receipt has no scoped revision")
				}
				// The receipt is an authorized projection of the original result.
				// Issuing a current token here would authorize its stale values.
				result.WorkItemRevision = previous.WorkItemRevision
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
			return conflict("stale_config_revision", "项目配置已更新，请重新加载创建表单后再提交")
		}
		if err := access.checkExpectedRoleDefaultsRevision(ctx, input.ExpectedRoleDefaultsRevision); err != nil {
			return err
		}
		if !targetsLocked {
			return crossSpaceLinkUnavailable()
		}
		if guard := input.CrossSpaceRelatedView; guard != nil {
			input.crossSpaceViewAttachment, err = resolveCrossSpaceViewAttachment(ctx, access, configRevision, input.TypeID, *guard)
			if err != nil {
				return err
			}
		}

		record, selectorFieldID, err := createRecordWithPipelineInTransaction(ctx, tx, access, principal, projectID, configRevision, input, dateRules, dateRuleProjectsLocked)
		if err != nil {
			return err
		}
		receipt := createRecordReceipt{TaskTemplateSelectorFieldID: selectorFieldID}
		result, err = access.projectRecord(ctx, record)
		if err != nil {
			return err
		}
		if public || key != "" {
			result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
			if err != nil {
				return err
			}
		}
		if key != "" {
			receipt.Record = recordReceipt(result, record.Values)
			receipt.WorkItemRevision = result.WorkItemRevision
			response, err := json.Marshal(receipt)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
				(tenant_id, project_id, member_id, installation_id, operation, key, request_hash, response)
				VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), 'create_record', $5, $6, $7)`,
				principal.TenantID, projectID, principal.MemberID, principal.InstallationID, key, digest[:], string(response))
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	return result, nil
}

func createRecordIdempotencyIdentity(actor Principal) (string, string) {
	if actor.IsApplication() {
		return "installation_id", actor.InstallationID
	}
	return "member_id", actor.MemberID
}

type createRecordReceipt struct {
	Record
	WorkItemRevision            WorkItemRevision `json:"workItemRevision"`
	TaskTemplateSelectorFieldID string           `json:"taskTemplateSelectorFieldId,omitempty"`
}

// Keep the authorized snapshot for retries, but persist only source attributes.
// Calculated fields must be projected anew because revisions and permissions may change.
func recordReceipt(projected Record, attributes map[string]json.RawMessage) Record {
	values := make(map[string]json.RawMessage, len(projected.Values))
	for id := range projected.Values {
		if value, exists := attributes[id]; exists {
			values[id] = value
		}
	}
	projected.Values = values
	return projected
}

func (s *Store) Record(ctx context.Context, principal Principal, projectID, recordID string) (Record, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Record{}, err
	}
	defer tx.Rollback()
	access, err := authorizeRecordRead(ctx, tx, principal, projectID)
	if err != nil {
		return Record{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return Record{}, err
	}
	record, err := findRecord(ctx, tx, principal.TenantID, projectID, recordID)
	if err != nil {
		return Record{}, err
	}
	record, err = access.projectRecord(ctx, record)
	if err != nil {
		return Record{}, err
	}
	hierarchy, err := loadRecordHierarchySummaries(ctx, tx, principal, []recordHierarchyScope{access.hierarchyScope(record.ID)})
	if err != nil {
		return Record{}, err
	}
	summary := hierarchy[0]
	record.Parent, record.ChildCount = summary.parent, &summary.childCount
	record.WorkItemRevision, err = access.workItemRevision(ctx, record.ID, authzsql.Active)
	if err != nil {
		return Record{}, err
	}
	return record, tx.Commit()
}

func projectRecordReplay(ctx context.Context, tx *sql.Tx, access recordAccess, tenantID, projectID string, receipt Record, useActiveRecord bool, selectorFieldID string) (Record, error) {
	if err := access.requireRecordVisibility(ctx, receipt.ID, useActiveRecord); err != nil {
		return Record{}, err
	}
	current, err := findRecordIncludingArchived(ctx, tx, tenantID, projectID, receipt.ID)
	if err != nil {
		return Record{}, err
	}
	if useActiveRecord {
		return access.projectRecord(ctx, current)
	}
	// Preserve the original revision and accessible content without using historical assignments as permissions.
	receipt.RoleAssignments = current.RoleAssignments
	if selectorFieldID != "" {
		allowed, err := access.canReadTaskTemplateSelector(ctx, current, selectorFieldID, true)
		if err != nil {
			return Record{}, err
		}
		if !allowed {
			receipt.TaskTemplateApplication = nil
		}
	}
	if application := receipt.TaskTemplateApplication; application != nil {
		if err := checkTaskTemplateReplayNodeAccess(ctx, access, current.ID, application.TemplateID, false); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || (domain.Status != 403 && domain.Status != 404) {
				return Record{}, err
			}
			receipt.TaskTemplateApplication = nil
		} else {
			for _, id := range application.TaskIDs {
				if err := access.requireRecordVisibility(ctx, id, access.actor.IsApplication()); err != nil {
					return Record{}, err
				}
			}
		}
	}
	return access.projectRecord(ctx, receipt)
}

type recordCreation struct {
	Record
	isTask                   bool
	configRevision           int64
	flow                     *recordFlowSnapshot
	taskDeliverables         *ProjectPlanDeliverables
	deliverableBudget        *int
	crossSpaceLinks          []CreateCrossSpaceRecordLinkInput
	crossSpaceViewAttachment *resolvedCrossSpaceViewAttachment
	holdInitialNode          bool
	businessLineSpaceID      string
	nodeAssignees            map[string][]string
	ownerNodeID              string
	importID                 string
}

func prepareRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, configRevision int64, input CreateRecordInput, write bool) (recordCreation, error) {
	isTask, workflowJSON, err := access.loadCreatableRecordType(ctx, input.TypeID, write)
	if err != nil {
		return recordCreation{}, err
	}
	creation := recordCreation{isTask: isTask, configRevision: configRevision, ownerNodeID: input.OwnerNodeID, crossSpaceViewAttachment: input.crossSpaceViewAttachment, importID: input.importID}
	if input.OwnerNodeID != "" && (input.OwnerID == "" || !configIdentifier.MatchString(input.OwnerNodeID)) {
		return recordCreation{}, invalid("invalid_task_owner_node", "请为节点任务提供所属工作项和有效节点")
	}
	if input.OwnerID != "" {
		if !creation.isTask {
			return recordCreation{}, invalid("task_fields_only", "所属工作项仅适用于任务")
		}
		if !ValidWorkItemID(input.OwnerID) {
			return recordCreation{}, invalid("invalid_owner", "请选择有效的归属工作项")
		}
		if err := access.requireVisible(ctx, input.OwnerID); err != nil {
			return recordCreation{}, err
		}
		parent, err := findRecord(ctx, tx, principal.TenantID, projectID, input.OwnerID)
		if err != nil {
			return recordCreation{}, err
		}
		if input.OwnerNodeID != "" {
			if err := validateRecordTaskOwnerNode(ctx, access, parent, input.OwnerNodeID, !input.taskTemplateNewParent); err != nil {
				return recordCreation{}, err
			}
		}
	}
	if err := validateAssignees(ctx, tx, principal.TenantID, projectID, input.AssigneeIDs); err != nil {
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
	result := Record{
		TypeID: input.TypeID, Title: input.Title, Status: workflow.InitialStatusID,
		Values: input.Values, Revision: 1, OwnerID: input.OwnerID, AssigneeIDs: input.AssigneeIDs, Workflow: workflow,
		Schedule: input.Schedule,
	}
	definition, err := loadProjectDefinition(ctx, tx, principal.TenantID, projectID, configRevision)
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
		result.RoleAssignments, err = validateRecordRoles(ctx, tx, principal, projectID, roles, input.RoleAssignments)
		if err != nil {
			return recordCreation{}, err
		}
	}
	if err := access.checkFieldWrites(ctx, result, input.Values); err != nil {
		return recordCreation{}, err
	}
	result.Values, err = recordDefaults(input.Values, definition, kind)
	if err != nil {
		return recordCreation{}, err
	}
	fields := projectTypeFields(definition, kind)
	members := make(map[string]struct{})
	for id, value := range input.Values {
		collectNewFieldMembers(members, fields[id], nil, value)
	}
	if err := validateNewFieldMembers(ctx, tx, principal.TenantID, projectID, members); err != nil {
		return recordCreation{}, err
	}
	if err := validateCreateFormFields(definition, kind, result.Values); err != nil {
		return recordCreation{}, err
	}
	selection, err := resolveProjectCreateBusinessLine(ctx, tx, principal.TenantID, projectID, kind.BusinessLineForm, result.Values, input.businessLineChoice(), write)
	if err != nil {
		return recordCreation{}, err
	}
	result.BusinessLineID, creation.businessLineSpaceID = selection.id, selection.spaceID
	workflowID := selectRecordCreationWorkflowForBusinessLine(kind, input.WorkflowID, result.Values, selection.routingKey)
	if input.ExpectedWorkflowID != nil && workflowID != *input.ExpectedWorkflowID {
		return recordCreation{}, staleWorkflowSelection()
	}
	result.inactiveRoleIDs, err = effectiveInactiveRecordRoleIDs(kind, input.RoleAppearanceOverrides, selection.routingKey, result.Values)
	if err != nil {
		return recordCreation{}, err
	}
	if err := validateInactiveRoleAssignments(result.RoleAssignments, result.inactiveRoleIDs); err != nil {
		return recordCreation{}, err
	}
	flow, err := buildRecordFlow(definition, kind, workflowID, workflow)
	if err != nil {
		return recordCreation{}, err
	}
	flow.apply(&result, workflowID)
	creation.crossSpaceLinks, err = prepareCrossSpaceFieldLinks(ctx, access, kind, workflowID, input.CrossSpaceFieldValues,
		input.ExpectedCrossSpaceFieldBindingsRevision, input.crossSpaceViewAttachment)
	if err != nil {
		return recordCreation{}, err
	}
	// Configured defaults can grant record roles after the submitted field writes pass authorization.
	if err := access.applyRecordRoleDefaults(ctx, kind, input.RoleAssignments, &result, selection.routingKey, selection.ancestorRoutingKeys...); err != nil {
		return recordCreation{}, err
	}
	if err := validateCreateFormRoles(definition, kind, result.RoleAssignments, result.inactiveRoleIDs...); err != nil {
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

func staleWorkflowSelection() error {
	return conflict("stale_workflow_selection", "自动选择的工作流与预期不一致，请刷新创建表单后重试")
}

func createRecordInTransaction(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, configRevision int64, input CreateRecordInput) (Record, error) {
	if automationExecutionForActor(ctx, principal) != nil {
		if err := requireAutomationRecordCreation(ctx, access, tx, principal, projectID, configRevision, input); err != nil {
			return Record{}, err
		}
	}
	creation, initialLinks, err := stageRecordWithInitialLinks(ctx, tx, access, principal, projectID, configRevision, input)
	if err != nil {
		return Record{}, err
	}
	if err := finishRecordWithInitialLinks(ctx, access, creation, initialLinks); err != nil {
		return Record{}, err
	}
	return creation.Record, nil
}

// createRecordWithPipelineInTransaction runs the full single-record creation
// pipeline (validation, numbering, flow pinning, search indexing, initial
// links, events/audit/outbox, default task templates, cross-project date rules,
// and deliverable automatic node reconciliation) inside an already-locked tx.
// Shared by Store.CreateRecord and background record import execution.
func createRecordWithPipelineInTransaction(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal,
	projectID string, configRevision int64, input CreateRecordInput, dateRules createRecordDateRulePlan, dateRuleProjectsLocked bool,
) (Record, string, error) {
	if automationExecutionForActor(ctx, principal) != nil {
		return Record{}, "", automationAuthorityUnavailable()
	}
	creation, initialLinks, err := stageRecordWithInitialLinks(ctx, tx, access, principal, projectID, configRevision, input)
	if err != nil {
		return Record{}, "", err
	}
	record := creation.Record
	template, err := selectCreateRecordTaskTemplate(ctx, access, configRevision, record, input.TaskTemplate)
	if err != nil {
		return Record{}, "", err
	}
	if template != nil && creation.flow != nil && creation.flow.NodeFlow != nil {
		creation.holdInitialNode = template.holdsParentNodeStart(creation.flow.NodeFlow.StartNodeID)
	}
	if err := finishRecordWithInitialLinks(ctx, access, creation, initialLinks); err != nil {
		return Record{}, "", err
	}
	var selectorFieldID string
	if template != nil {
		record.TaskTemplateApplication, err = applyCreateRecordTaskTemplate(ctx, tx, access, principal, projectID, configRevision, record, *template, input.TaskTemplate)
		if err != nil {
			return Record{}, "", err
		}
		if template.CreateCondition != nil && (input.TaskTemplate == nil || input.TaskTemplate.ID == "") {
			selectorFieldID = template.CreateCondition.FieldID
		}
	}
	if err := applyCreateRecordDateRules(ctx, access, &record, creation.flow, dateRules, dateRuleProjectsLocked); err != nil {
		return Record{}, "", err
	}
	seeds := []string{record.ID}
	if record.TaskTemplateApplication != nil {
		seeds = append(seeds, record.TaskTemplateApplication.TaskIDs...)
	}
	changed, err := reconcileDeliverableAutomaticNodes(ctx, tx, principal, projectID, seeds...)
	if err != nil {
		return Record{}, "", err
	}
	if len(changed) != 0 {
		application := record.TaskTemplateApplication
		record, err = findRecord(ctx, tx, principal.TenantID, projectID, record.ID)
		if err != nil {
			return Record{}, "", err
		}
		record.TaskTemplateApplication = application
	}
	return record, selectorFieldID, nil
}

func stageRecordWithInitialLinks(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, configRevision int64, input CreateRecordInput) (recordCreation, []Link, error) {
	creation, err := stageRecordCreation(ctx, tx, access, principal, projectID, configRevision, input)
	if err != nil {
		return recordCreation{}, nil, err
	}
	initialLinks, err := stageInitialRecordLinks(ctx, access, configRevision, creation, input.InitialLinks)
	if err != nil {
		return recordCreation{}, nil, err
	}
	return creation, initialLinks, nil
}

func stageInitialRecordLinks(ctx context.Context, access recordAccess, configRevision int64, creation recordCreation, links []CreateRecordInitialLink) ([]Link, error) {
	initialLinks, err := createInitialRecordLinks(ctx, access, configRevision, creation.ID, links)
	if err != nil {
		return nil, err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, creation.ID); err != nil {
		return nil, err
	}
	return initialLinks, nil
}

func finishRecordWithInitialLinks(ctx context.Context, access recordAccess, creation recordCreation, initialLinks []Link) error {
	if attachment := creation.crossSpaceViewAttachment; attachment != nil {
		if err := requireCrossSpaceRelatedViewFilterMatch(ctx, access, attachment.filter, creation.ID); err != nil {
			return err
		}
	}
	if err := finishRecordCreation(ctx, access, creation, initialLinks); err != nil {
		return err
	}
	tx, principal, projectID := access.tx, access.actor, access.projectID
	var deferredPaths []crossSpacePathCheck
	for _, link := range creation.crossSpaceLinks {
		if attachment := creation.crossSpaceViewAttachment; attachment != nil && link.RelationID == attachment.link.RelationID {
			// All links are sorted by relation before acquiring these locks.
			relation, err := loadCrossSpaceRelation(ctx, tx, principal.TenantID, link.RelationID, true)
			if err != nil {
				return maskCrossSpaceLinkMissing(err)
			}
			if relation.Revision != attachment.relationRevision {
				return staleCrossSpaceViewRelation()
			}
		}
		if _, err := createCrossSpaceRecordLinkInTransaction(ctx, tx, principal, projectID, creation.ID, link, &deferredPaths); err != nil {
			return maskCrossSpaceLinkMissing(err)
		}
	}
	// Evaluate paths after the other submitted fields have staged their edges,
	// without changing the existing relation-lock order.
	var overCapacity bool
	for _, path := range deferredPaths {
		if err := path.require(ctx, tx, principal); err != nil {
			return err
		}
		overCapacity = overCapacity || path.overCapacity
	}
	if overCapacity {
		return crossSpaceLinkLimit()
	}
	if attachment := creation.crossSpaceViewAttachment; attachment != nil {
		targets := []RelatedViewAttachTarget{{ProjectID: projectID, RecordID: creation.ID}}
		return requireCrossSpaceRelatedViewWriteFilter(ctx, tx, principal, attachment.link.TargetProjectID, attachment.link.TargetRecordID, attachment.viewID, targets)
	}
	return nil
}

func stageRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, configRevision int64, input CreateRecordInput) (recordCreation, error) {
	creation, err := prepareRecordCreation(ctx, tx, access, principal, projectID, configRevision, input, true)
	if err != nil {
		return recordCreation{}, err
	}
	return stagePreparedRecordCreation(ctx, tx, access, principal, projectID, configRevision, input, creation)
}

func stagePreparedRecordCreation(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, configRevision int64,
	input CreateRecordInput, creation recordCreation,
) (recordCreation, error) {
	var err error
	creation.ID, err = newSystemID()
	if err != nil {
		return recordCreation{}, err
	}
	number, err := allocateRecordNumber(ctx, tx, principal.TenantID, projectID, configRevision, creation.TypeID)
	if err != nil {
		return recordCreation{}, err
	}
	creation.DisplayCode = number.displayCode
	result := creation.Record
	if err := pinRecordFlow(ctx, tx, principal.TenantID, projectID, configRevision, result, *creation.flow); err != nil {
		return recordCreation{}, err
	}
	attributes, err := json.Marshal(result.Values)
	if err != nil {
		return recordCreation{}, err
	}
	inactiveRoleIDs, err := recordInactiveRoleIDsColumn(result.inactiveRoleIDs)
	if err != nil {
		return recordCreation{}, err
	}
	startDate, dueDate, estimateMinutes := result.Schedule.columns()
	if _, err := tx.ExecContext(ctx, `INSERT INTO records
		(tenant_id, project_id, id, type_id, title, status, attributes, config_revision,
		 planned_start_date, planned_due_date, estimate_minutes, flow_key, created_by_member_id, business_line_id, business_line_space_id, inactive_role_ids,
		 number_series_id, record_number)
		VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, NULLIF($9, '')::date, NULLIF($10, '')::date, $11, $12,
			NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, ''), $16, NULLIF($17, ''), $18)`,
		principal.TenantID, projectID, result.ID, result.TypeID, result.Title, result.Status, string(attributes), configRevision,
		startDate, dueDate, estimateMinutes, result.WorkflowID, principal.MemberID, result.BusinessLineID, creation.businessLineSpaceID, inactiveRoleIDs,
		number.seriesID, number.number); err != nil {
		return recordCreation{}, err
	}
	fieldIDs := slices.Sorted(maps.Keys(result.Values))
	if err := syncRecordSearchText(ctx, tx, principal.TenantID, projectID, result, true, fieldIDs); err != nil {
		return recordCreation{}, err
	}
	if err := claimRecordAttachments(ctx, tx, principal, projectID, result, fieldIDs); err != nil {
		return recordCreation{}, err
	}
	if creation.isTask {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tasks
			(tenant_id, project_id, id, owner_id, base_duration_workdays)
			VALUES ($1, $2, $3::uuid, $4::uuid, $5)`,
			principal.TenantID, projectID, result.ID,
			sql.NullString{String: input.OwnerID, Valid: input.OwnerID != ""}, input.taskTemplateBaseDuration); err != nil {
			return recordCreation{}, err
		}
		if input.OwnerNodeID != "" {
			if err := saveRecordTaskNodeBinding(ctx, access, input.OwnerID, result, input.OwnerNodeID); err != nil {
				return recordCreation{}, err
			}
		}
	}
	if len(input.AssigneeIDs) > 0 {
		if err := replaceAssignees(ctx, tx, principal.TenantID, projectID, result.ID, input.AssigneeIDs); err != nil {
			return recordCreation{}, err
		}
	}
	if len(result.RoleAssignments) > 0 {
		if err := replaceRecordRoles(ctx, tx, principal.TenantID, projectID, result.ID, result.RoleAssignments); err != nil {
			return recordCreation{}, err
		}
	}
	return creation, nil
}

func finishRecordCreation(ctx context.Context, access recordAccess, creation recordCreation, initialLinks []Link) error {
	tx, principal, projectID := access.tx, access.actor, access.projectID
	result := creation.Record
	owners, err := initializeRecordNodeAssignees(ctx, tx, principal.TenantID, projectID, result.ID, creation.nodeAssignees)
	if err != nil {
		return err
	}
	var startedNode *RecordNodeAttempt
	if creation.flow != nil && creation.flow.NodeFlow != nil {
		if err := insertRecordNodePresets(ctx, tx, principal.TenantID, projectID, result.ID, *creation.flow.NodeFlow); err != nil {
			return err
		}
		if !creation.holdInitialNode {
			state := newRecordNodeState(*creation.flow.NodeFlow)
			if err := saveRecordNodeState(ctx, tx, principal.TenantID, projectID, result.ID, state); err != nil {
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
	if result.WorkflowID != "" {
		data["workflowId"] = result.WorkflowID
	}
	if creation.importID != "" {
		data["origin"] = "import"
		data["importId"] = creation.importID
	}
	changes := recordContentChanges(Record{}, result, slices.Sorted(maps.Keys(result.Values)))
	if err := appendEventWithChanges(ctx, tx, principal, projectID, "work_item.created", recordResource(result), data, changes); err != nil {
		return err
	}
	if creation.ownerNodeID != "" {
		if err := appendRecordTaskNodeChanged(ctx, tx, principal, projectID, result.OwnerID, result, "", creation.ownerNodeID); err != nil {
			return err
		}
	}
	for _, link := range initialLinks {
		if err := appendLinkEvent(ctx, tx, principal, projectID, "work_item.linked", link); err != nil {
			return err
		}
	}
	if len(result.RoleAssignments) > 0 {
		if err := appendRecordRolesChangedFrom(ctx, tx, principal, projectID, Record{}, result, changedRecordRoles(nil, result.RoleAssignments)); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(owners)) {
		if err := appendRecordNodeAssigneesChanged(ctx, tx, principal, projectID, result, id, nil, owners[id]); err != nil {
			return err
		}
	}
	if startedNode != nil {
		if err := appendRecordNodeActivated(ctx, tx, principal, projectID, result, *startedNode); err != nil {
			return err
		}
	}
	if err := generateRecordPlanDeliverables(ctx, access, creation); err != nil {
		return err
	}
	if statusCategory(result.Workflow, result.Status) == "done" {
		return requirePlanDeliverablesCompleted(ctx, tx, principal.TenantID, projectID, result, "", creation.taskDeliverables)
	}
	return nil
}

type recordUpdate struct {
	UpdateRecordInput
	workItemRevision                WorkItemRevision
	scheduleProvided                bool
	batch                           bool
	batchTransitionAttachmentClaims map[string]string
	roleAssignmentPatchID           string
	removedDeliverableLinks         []Link
	deferRecordAudienceCheck        bool
}

func normalizeRecordUpdate(principal Principal, input UpdateRecordInput) (recordUpdate, error) {
	return normalizeRecordUpdateInput(principal, input, input.Revision > 0)
}

func normalizeRecordUpdateInput(principal Principal, input UpdateRecordInput, validRevision bool) (recordUpdate, error) {
	if principal.IsApplication() && (input.AssigneeIDs != nil || input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil || input.Status != nil || input.TransitionValues != nil) {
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
	if input.BusinessLineID != nil && *input.BusinessLineID != "" && !configIdentifier.MatchString(*input.BusinessLineID) {
		return recordUpdate{}, invalid("invalid_business_line", "业务线标识无效")
	}
	var err error
	input.RoleAssignments, err = normalizeRecordRoles(input.RoleAssignments)
	if err != nil {
		return recordUpdate{}, err
	}
	if input.AssigneeIDs != nil {
		input.AssigneeIDs, err = normalizeAssignees(input.AssigneeIDs)
		if err != nil {
			return recordUpdate{}, err
		}
	}
	scheduleProvided := input.Schedule != nil
	input.Schedule, err = normalizeSchedule(input.Schedule)
	if err != nil {
		return recordUpdate{}, err
	}
	return recordUpdate{UpdateRecordInput: input, scheduleProvided: scheduleProvided}, nil
}

func (s *Store) UpdateRecord(ctx context.Context, principal Principal, projectID, recordID string, input UpdateRecordInput) (Record, error) {
	update, err := normalizeRecordUpdate(principal, input)
	if err != nil {
		return Record{}, err
	}
	return s.updateRecordCommand(ctx, principal, projectID, recordID, update)
}

func (s *Store) UpdateWorkItem(ctx context.Context, principal Principal, projectID, recordID string, input UpdateWorkItemInput) (Record, error) {
	update, err := normalizeRecordUpdateInput(principal, input.UpdateRecordInput, input.Revision.Valid())
	if err != nil {
		return Record{}, err
	}
	update.workItemRevision = input.Revision
	return s.updateRecordCommand(ctx, principal, projectID, recordID, update)
}

func (s *Store) updateRecordCommand(ctx context.Context, principal Principal, projectID, recordID string, update recordUpdate) (Record, error) {
	var result Record
	guardTenant := update.Status != nil && !principal.IsApplication()
	err := s.writeProjectWithTenantGuard(ctx, principal, projectID, ApplicationScopeWorkItemsWrite, guardTenant, func(tx *sql.Tx, configRevision int64) error {
		if update.workItemRevision != "" && principal.IsApplication() {
			if err := appInstallationAccess(ctx, tx, principal, ApplicationScopeWorkItemsRead, true); err != nil {
				return err
			}
		}
		access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return err
		}
		result, err = updateRecordInTransaction(ctx, access, configRevision, recordID, update, false)
		if err == nil && update.workItemRevision != "" {
			result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
		}
		return err
	})
	if err != nil {
		return Record{}, err
	}
	return result, nil
}

func updateRecordInTransaction(ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate, dryRun bool) (Record, error) {
	return applyRecordUpdate(ctx, access, configRevision, recordID, input, dryRun, nil)
}

func applyRecordUpdate(ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate,
	dryRun bool, crossSpaceStatus *crossSpaceStatusWrite,
) (Record, error) {
	tx, principal, projectID := access.tx, access.actor, access.projectID
	if crossSpaceStatus != nil && !crossSpaceStatus.matches(ctx, access, configRevision, recordID, input, dryRun) {
		return Record{}, crossSpaceSyncWriteDenied()
	}
	eventCause := automationCauseFrom(ctx, tx, principal.TenantID)
	if err := access.requireVisible(ctx, recordID); err != nil {
		return Record{}, err
	}
	before, err := findRecord(ctx, tx, principal.TenantID, projectID, recordID)
	if err != nil {
		return Record{}, err
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
		return Record{}, conflict("stale_config_revision", "项目配置已更新，请重新加载详情表单后再提交")
	}
	if input.workItemRevision == "" && before.Revision != input.Revision {
		return Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	command := automationActionFrom(ctx, principal)
	if (principal.IsApplication() && (input.Status != nil || input.TransitionValues != nil)) ||
		(command != nil && command.action.Kind == automationTransitionStatus) {
		if err := requireAutomationStatusTransition(ctx, access, before, input, dryRun); err != nil {
			return Record{}, err
		}
	} else if automationExecutionForActor(ctx, principal) != nil {
		if err := requireAutomationFieldUpdate(ctx, access, before, input, dryRun); err != nil {
			return Record{}, err
		}
	}
	if crossSpaceStatus != nil && (before.Status != crossSpaceStatus.from || before.WorkflowID != crossSpaceStatus.workflowID) {
		return Record{}, conflict("stale_cross_space_flow_status", "目标工作项当前状态已变化")
	}
	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return Record{}, err
	}
	lockActionGroups := !dryRun || (input.batch && access.writing)
	if input.batch {
		if err := action.require(ctx, access, before, action.policy.BatchUpdate, lockActionGroups); err != nil {
			return Record{}, err
		}
	}
	ordinaryUpdate := input.Title != nil || input.Values != nil || input.scheduleProvided || input.AssigneeIDs != nil || input.RoleAssignments != nil || len(input.RoleAppearanceOverrides) > 0 || input.BusinessLineID != nil
	if ordinaryUpdate {
		if err := action.require(ctx, access, before, action.policy.Update, lockActionGroups); err != nil {
			return Record{}, err
		}
	}
	if input.Status != nil || input.TransitionValues != nil {
		if err := action.require(ctx, access, before, action.policy.Transition, lockActionGroups); err != nil {
			return Record{}, err
		}
	}
	if input.batch && input.Status != nil {
		if before.HasNodeFlow {
			return Record{}, conflict("record_uses_node_flow", "节点流程的状态由节点操作更新")
		}
		if before.Status == *input.Status {
			return Record{}, conflict("record_already_in_status", "工作项已处于所选状态")
		}
	}
	if err := access.checkFieldWrites(ctx, before, input.Values); err != nil {
		return Record{}, err
	}
	result := before
	var businessLineSpaceID, nextLineKey string
	businessLineChanged := input.BusinessLineID != nil && *input.BusinessLineID != before.BusinessLineID
	if businessLineChanged {
		result.BusinessLineID = *input.BusinessLineID
		if result.BusinessLineID != "" {
			businessLineSpaceID, nextLineKey, _, err = resolveRecordBusinessLine(ctx, tx, principal.TenantID, projectID, result.BusinessLineID, !dryRun)
			if err != nil {
				return Record{}, err
			}
		}
	}
	if input.scheduleProvided {
		if !before.Schedule.equal(input.Schedule) {
			if err := requireRecordSchedulePublication(ctx, access, before); err != nil {
				return Record{}, err
			}
		}
		_, previousDue, _ := before.Schedule.columns()
		_, due, _ := input.Schedule.columns()
		if due != previousDue {
			if err := validateRecordMilestoneTaskDue(ctx, access, before, due); err != nil {
				return Record{}, err
			}
		}
		result.Schedule = input.Schedule
	}
	if input.Title != nil {
		title, err := normalizeTitle(*input.Title)
		if err != nil {
			return Record{}, err
		}
		result.Title = title
	}
	if input.Status != nil {
		if !slices.ContainsFunc(before.Workflow.Statuses, func(status WorkflowStatus) bool { return status.ID == *input.Status }) {
			return Record{}, invalid("unknown_status", "请选择当前工作项流程中的状态")
		}
		result.Status = *input.Status
	}
	if input.AssigneeIDs != nil {
		if err := validateAssignees(ctx, tx, principal.TenantID, projectID, input.AssigneeIDs); err != nil {
			return Record{}, err
		}
		result.AssigneeIDs = input.AssigneeIDs
	}
	if input.RoleAssignments != nil {
		var retained map[string][]string
		if input.roleAssignmentPatchID != "" {
			retained = before.RoleAssignments
		}
		assignments, err := validateRecordRoleAssignments(ctx, tx, principal, projectID, before.RoleDefinitions, input.RoleAssignments, retained, input.roleAssignmentPatchID != "")
		if err != nil {
			return Record{}, err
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
		return Record{}, err
	}
	statusChanged := result.Status != before.Status
	archiveOnEnter := statusChanged && statusArchivesOnEnter(before.Workflow, result.Status)
	var form *RecordTransitionForm
	if statusChanged {
		if before.HasNodeFlow {
			return Record{}, conflict("record_uses_node_flow", "节点流程的状态由节点操作更新")
		}
		form, err = authorizeRecordTransition(principal, before, result.Status)
		if err != nil {
			return Record{}, err
		}
		if principal.IsApplication() {
			if err := requireAutomationTransitionForm(form); err != nil {
				return Record{}, err
			}
		}
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.Values); err != nil {
			return Record{}, err
		}
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.TransitionValues); err != nil {
			return Record{}, err
		}
		if archiveOnEnter {
			if err := action.require(ctx, access, before, action.policy.Archive, lockActionGroups); err != nil {
				return Record{}, err
			}
			if err := access.requireCompleteRecordLifecycleTopology(ctx); err != nil {
				return Record{}, err
			}
		}
		cause, err := checkRecordTransitionPredecessors(ctx, tx, principal.TenantID, projectID, before, result.Status, crossSpaceStatus != nil)
		if err != nil {
			return Record{}, err
		}
		eventCause = mergeAutomationCause(eventCause, cause)
	} else if input.TransitionValues != nil {
		return Record{}, invalid("unexpected_transition_values", "提交流转表单时须变更工作项状态")
	}
	values, historicalSubmission, err := prepareRecordValues(ctx, tx, principal.TenantID, projectID, configRevision,
		access.memberID(), before, input.UpdateRecordInput, form, input.removedDeliverableLinks)
	if err != nil {
		return Record{}, err
	}
	if statusChanged {
		collectCause := crossSpaceStatus != nil
		if enteredRecordDone(before, result) {
			cause, err := checkTaskPlanDeliverablesCompleted(ctx, tx, principal.TenantID, projectID, before, nil, collectCause)
			if err != nil {
				return Record{}, err
			}
			eventCause = mergeAutomationCause(eventCause, cause)
		}
		cause, err := checkCrossSpaceFlowPrerequisites(ctx, access, before.ID,
			CrossSpaceFlowTarget{FromStatusID: before.Status, ToStatusID: result.Status}, collectCause)
		if err != nil {
			return Record{}, err
		}
		eventCause = mergeAutomationCause(eventCause, cause)
	}
	if archiveOnEnter {
		// Graph checks use the candidate status reached by this transition.
		if err := checkRecordArchive(ctx, tx, principal.TenantID, projectID, result); err != nil {
			return Record{}, err
		}
		archivedAt := recordArchiveTime()
		result.ArchivedAt = &archivedAt
	}
	result.Values = values
	assigneesChanged := !slices.Equal(before.AssigneeIDs, result.AssigneeIDs)
	var taskAssigneesChanged bool
	if assigneesChanged {
		if err := tx.QueryRowContext(ctx, `SELECT is_task FROM entity_types WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
			principal.TenantID, projectID, result.TypeID).Scan(&taskAssigneesChanged); err != nil {
			return Record{}, err
		}
		if taskAssigneesChanged {
			if err := requireRecordSchedulePublication(ctx, access, before); err != nil {
				return Record{}, err
			}
		}
	}
	scheduleChanged := !result.Schedule.equal(before.Schedule)
	titleChanged := result.Title != before.Title
	changedIDs := changedRecordFields(before.Values, result.Values)
	if err := requireDeliverableFieldPublication(ctx, access, configRevision, before, changedIDs); err != nil {
		return Record{}, err
	}
	fieldsChanged := titleChanged || len(changedIDs) > 0
	changedRoleIDs := changedRecordRoles(before.RoleAssignments, result.RoleAssignments)
	roleAppearanceChanged := len(activatedRoleIDs)+len(deactivatedRoleIDs) > 0
	if input.batch {
		if input.Status == nil {
			if err := access.checkBatchAttachmentChanges(ctx, result, changedIDs); err != nil {
				return Record{}, err
			}
		}
		if dryRun {
			if err := access.checkProspectiveRecordAudience(ctx, result); err != nil {
				return result, err
			}
		}
	} else if dryRun && automationExecutionForActor(ctx, principal) != nil {
		if err := access.checkAutomationRecordAudience(ctx, result); err != nil {
			return Record{}, err
		}
	} else if dryRun {
		if err := access.checkProspectiveRecordAudience(ctx, result); err != nil {
			return Record{}, err
		}
	}
	// Preflight uses the same rule selection and roster limit as the write.
	var plannedNodeAssignees map[string][]string
	if before.HasNodeFlow && (len(changedIDs) > 0 || businessLineChanged || roleAppearanceChanged || len(changedRoleIDs) > 0) {
		var previousLineKey string
		if businessLineChanged && before.BusinessLineID != "" {
			previousLineKey, err = readHistoricalRecordBusinessLineRoutingKey(ctx, tx, principal.TenantID, projectID, before.ID)
			if err != nil {
				return Record{}, err
			}
		}
		plannedNodeAssignees, err = planRecordNodeAssigneeRefills(ctx, access, before, result, previousLineKey, nextLineKey)
		if err != nil {
			return Record{}, err
		}
	}
	if input.workItemRevision != "" {
		if err := access.requireWorkItemRevision(ctx, before.ID, input.workItemRevision); err != nil {
			return Record{}, err
		}
	}
	if dryRun {
		if input.batch {
			if input.Status != nil {
				if err := updateRecordAttachmentClaims(ctx, tx, principal, projectID, result, changedIDs, true, input.batchTransitionAttachmentClaims); err != nil {
					return Record{}, err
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
		return Record{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	var inactiveRoleIDs any
	if roleAppearanceChanged {
		inactiveRoleIDs, err = recordInactiveRoleIDsColumn(result.inactiveRoleIDs)
		if err != nil {
			return Record{}, err
		}
	}
	startDate, dueDate, estimateMinutes := result.Schedule.columns()
	err = tx.QueryRowContext(ctx, `UPDATE records SET status = $4, title = $5, attributes = $6, revision = revision + 1,
		planned_start_date = NULLIF($8, '')::date, planned_due_date = NULLIF($9, '')::date, estimate_minutes = $10,
		business_line_id = CASE WHEN $11 THEN NULLIF($12, '') ELSE business_line_id END,
		business_line_space_id = CASE WHEN $11 THEN NULLIF($13, '') ELSE business_line_space_id END,
		inactive_role_ids = CASE WHEN $14 THEN $15::jsonb ELSE inactive_role_ids END, archived_at = $16
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $7 RETURNING revision`,
		principal.TenantID, projectID, recordID, result.Status, result.Title, string(attributes), before.Revision,
		startDate, dueDate, estimateMinutes, businessLineChanged, result.BusinessLineID, businessLineSpaceID, roleAppearanceChanged, inactiveRoleIDs,
		result.ArchivedAt).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return Record{}, err
	}
	if err := syncRecordSearchText(ctx, tx, principal.TenantID, projectID, result, titleChanged, changedIDs); err != nil {
		return Record{}, err
	}
	if err := claimRecordAttachments(ctx, tx, principal, projectID, result, changedIDs); err != nil {
		return Record{}, err
	}
	// Persist both rosters before publishing events so downstream audience checks
	// see the complete update. Keep the history and outbox order of the events.
	if assigneesChanged {
		if err := replaceAssignees(ctx, tx, principal.TenantID, projectID, recordID, result.AssigneeIDs); err != nil {
			return Record{}, err
		}
	}
	var revokedAttempts []recordNodeAttemptRef
	if len(changedRoleIDs) > 0 {
		revokedAttempts, err = invalidateRecordNodeRoleVotes(ctx, tx, principal.TenantID, projectID, recordID, before.RoleAssignments, result.RoleAssignments)
		if err != nil {
			return Record{}, err
		}
		assignments := result.RoleAssignments
		if id := input.roleAssignmentPatchID; id != "" {
			assignments = map[string][]string{id: result.RoleAssignments[id]}
		}
		if err := replaceRecordRoleAssignments(ctx, tx, principal.TenantID, projectID, recordID, input.roleAssignmentPatchID, assignments); err != nil {
			return Record{}, err
		}
	}
	ctx = withAutomationCause(ctx, tx, principal.TenantID, eventCause)
	if scheduleChanged {
		if err := appendEvent(ctx, tx, principal, projectID, "work_item.schedule_changed", recordResource(result),
			map[string]any{"previousSchedule": before.Schedule, "schedule": result.Schedule}); err != nil {
			return Record{}, err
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
		if err := appendEvent(ctx, tx, principal, projectID, recordBusinessLineChangedEvent, recordResource(result), data); err != nil {
			return Record{}, err
		}
	}
	if fieldsChanged {
		if err := appendEventWithChanges(ctx, tx, principal, projectID, "work_item.updated", recordResource(result),
			map[string]any{"titleChanged": titleChanged, "fieldIds": changedIDs}, recordContentChanges(before, result, changedIDs)); err != nil {
			return Record{}, err
		}
	}
	if assigneesChanged {
		if err := appendEvent(ctx, tx, principal, projectID, recordAssigneesChangedEvent, recordResource(result),
			map[string]any{"previousAssigneeIds": before.AssigneeIDs, "assigneeIds": result.AssigneeIDs}); err != nil {
			return Record{}, err
		}
	}
	if len(changedRoleIDs) > 0 {
		if err := appendRecordRolesChangedFrom(ctx, tx, principal, projectID, before, result, changedRoleIDs); err != nil {
			return Record{}, err
		}
		if err := appendRecordNodeConfirmationsRevoked(ctx, tx, principal, projectID, result, revokedAttempts); err != nil {
			return Record{}, err
		}
	}
	if roleAppearanceChanged {
		if err := appendRecordRoleAppearanceChanged(ctx, tx, principal, projectID, result, activatedRoleIDs, deactivatedRoleIDs); err != nil {
			return Record{}, err
		}
	}
	if statusChanged {
		var audit crossSpaceEventAudit
		if crossSpaceStatus != nil {
			audit = crossSpaceStatus.audit(result.ArchivedAt, archiveOnEnter, eventCause)
		}
		if err := appendProjectEventWithChanges(ctx, tx, principal, projectID, "work_item.status_changed", recordResource(result),
			map[string]any{"previousStatus": before.Status, "status": result.Status}, historicalSubmission, audit); err != nil {
			return Record{}, err
		}
		if archiveOnEnter {
			if err := appendProjectEventWithChanges(ctx, tx, principal, projectID, "work_item.archived", recordResource(result),
				map[string]time.Time{"archivedAt": *result.ArchivedAt}, nil, audit); err != nil {
				return Record{}, err
			}
		}
	}
	if len(plannedNodeAssignees) > 0 {
		// Role assignments and appearance must already be stored for the audience check.
		refills, err := initializeRecordNodeAssignees(ctx, tx, principal.TenantID, projectID, result.ID, plannedNodeAssignees)
		if err != nil {
			return Record{}, err
		}
		if err := appendRecordNodeAssigneeRefillEvents(ctx, tx, principal, projectID, result, refills); err != nil {
			return Record{}, err
		}
	}
	if !input.deferRecordAudienceCheck {
		if err := access.requireRecordAudienceAfterWrite(ctx, result.ID); err != nil {
			return Record{}, err
		}
	}
	if statusChanged {
		wakeActor := principal
		var startEvidence nodeStartEvidence
		var deliverableEvidence deliverableCauseEvidence
		if crossSpaceStatus != nil {
			// These rechecks have their own system origin and carry the validated transition's cause.
			wakeActor = Principal{TenantID: principal.TenantID}
			startEvidence = nodeStartEvidence{collectCause: true, internal: true}
			deliverableEvidence = deliverableCauseEvidence{
				collectPrerequisiteCauses: true,
				inherited:                 completedRecordCause{tx: tx, tenantID: principal.TenantID, projectID: projectID, recordID: result.ID, cause: eventCause},
			}
		}
		if err := wakePlanNodeStartsForCompletedTask(ctx, tx, wakeActor, projectID, before, result, startEvidence); err != nil {
			return Record{}, err
		}
		if enteredRecordDone(before, result) {
			changed, err := reconcileDeliverableNodesWithCauseEvidence(ctx, tx, wakeActor, projectID, deliverableEvidence, result.ID)
			if err != nil {
				return Record{}, err
			}
			if len(changed) != 0 {
				result, err = findRecordIncludingArchived(ctx, tx, principal.TenantID, projectID, result.ID)
				if err != nil {
					return Record{}, err
				}
			}
		}
	}
	if input.batch {
		return result, nil
	}
	return access.projectRecord(ctx, result)
}

func normalizeTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return "", invalid("invalid_title", "标题应为 1 至 200 个字符")
	}
	return title, nil
}

func validateIncomingLinkFilters(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	values map[string]json.RawMessage, removedLinks []Link) error {
	body, err := json.Marshal(values)
	if err != nil {
		return invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	removed, err := json.Marshal(removedLinks)
	if err != nil {
		return err
	}
	var hasConflict bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_links l JOIN relation_defs d
			ON (d.tenant_id, d.project_id, d.id) = (l.tenant_id, l.project_id, l.relation_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.target_id = $3
			AND d.target_field_id IS NOT NULL
			AND ($4::jsonb ->> d.target_field_id) IS DISTINCT FROM d.target_option_id
			AND NOT EXISTS (SELECT 1 FROM jsonb_to_recordset(COALESCE(NULLIF($5::jsonb, 'null'::jsonb), '[]'::jsonb))
				AS removed("relationId" text, "sourceId" uuid, "targetId" uuid)
				WHERE (removed."relationId", removed."sourceId", removed."targetId") = (l.relation_id, l.source_id, l.target_id))
	)`, tenantID, projectID, recordID, string(body), string(removed)).Scan(&hasConflict)
	if err == nil && hasConflict {
		return conflict("relation_filter_conflict", "字段修改会使已有的关联失效，请先调整关联")
	}
	return err
}

func normalizeAssignees(memberIDs []string) ([]string, error) {
	if len(memberIDs) > 50 {
		return nil, invalid("too_many_assignees", "单条工作项最多指派 50 人")
	}
	ids := make([]string, len(memberIDs))
	copy(ids, memberIDs)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func validateAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error {
	for _, memberID := range memberIDs {
		var found bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
			WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id = $3 AND m.disabled_at IS NULL)`,
			tenantID, projectID, memberID).Scan(&found); err != nil {
			return err
		}
		if !found {
			return invalid("invalid_assignee", "执行人员必须是当前项目的成员")
		}
	}
	return nil
}

func replaceAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) error {
	_, err := tx.ExecContext(ctx, `WITH requested AS MATERIALIZED (
		SELECT member_id FROM unnest($4::text[]) AS assignment(member_id)
	), removed AS (
		DELETE FROM record_assignees current_assignment
		WHERE (current_assignment.tenant_id,current_assignment.project_id,current_assignment.record_id)=($1,$2,$3)
			AND NOT EXISTS (SELECT 1 FROM requested w WHERE w.member_id=current_assignment.member_id)
	)
	INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id)
	SELECT $1, $2, $3, member_id FROM requested WHERE true
	ON CONFLICT (tenant_id, project_id, record_id, member_id) DO NOTHING`,
		tenantID, projectID, recordID, memberIDs)
	return err
}

func validateFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, values, previous map[string]json.RawMessage) error {
	var missingRequired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM field_defs WHERE
		tenant_id = $1 AND project_id = $2 AND type_id = $3 AND required
		AND NOT (id = ANY($4::text[])))`, tenantID, projectID, typeID, slices.AppendSeq([]string{}, maps.Keys(values))).Scan(&missingRequired); err != nil {
		return err
	}
	if missingRequired {
		return invalid("required_field", "请填写所有必填字段")
	}
	members := make(map[string]struct{})
	for fieldID, raw := range values {
		field, err := recordFieldKind(ctx, tx, tenantID, projectID, typeID, fieldID)
		if err != nil {
			return err
		}
		if _, err := validateFieldValue(field, raw); err != nil {
			return err
		}
		if options := choiceFieldOptions(field, raw); len(options) > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM field_options
				WHERE (tenant_id, project_id, type_id, field_id) = ($1, $2, $3, $4) AND id = ANY($5::text[])`,
				tenantID, projectID, typeID, fieldID, options).Scan(&count); err != nil {
				return err
			}
			if count != len(options) {
				return invalid("invalid_field_option", "字段选项无效")
			}
		}
		collectNewFieldMembers(members, field, previous[fieldID], raw)
	}
	return validateNewFieldMembers(ctx, tx, tenantID, projectID, members)
}

func recordFieldKind(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID, fieldID string) (Field, error) {
	if strings.ContainsRune(fieldID, 0) {
		return Field{}, invalid("invalid_field", "无效的字段标识")
	}
	var field Field
	var children []byte
	err := tx.QueryRowContext(ctx, `SELECT kind, required, compound_children, COALESCE(compound_layout, '') FROM field_defs
		WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND id = $4`,
		tenantID, projectID, typeID, fieldID).Scan(&field.Kind, &field.Required, &children, &field.CompoundLayout)
	if errors.Is(err, sql.ErrNoRows) {
		return Field{}, invalid("unknown_field", "字段不属于当前工作项类型")
	}
	if err == nil && field.Kind == compoundFieldKind {
		err = json.Unmarshal(children, &field.Children)
	}
	return field, err
}
