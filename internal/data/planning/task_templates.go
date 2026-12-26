package planning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const taskTemplateTaskBeforeNode = "task_before_node"

type taskTemplateApplicationReceipt struct {
	planningbiz.ApplyTaskTemplateResult
	OwnerNodeWorkflow *planningmodel.TaskTemplateOwnerNodeWorkflow `json:"ownerNodeWorkflow,omitempty"`
	ScheduleRuleNodes []string                                     `json:"scheduleRuleNodes,omitempty"`
}

func loadTaskTemplatesRaw(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]byte, error) {
	if revision == 0 {
		return []byte("[]"), nil
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(snapshot->'taskTemplates', 'null'::jsonb), '[]'::jsonb)
		FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`,
		tenantID, projectID, revision).Scan(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func loadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]configmodel.TaskTemplate, error) {
	items := []configmodel.TaskTemplate{}
	if revision == 0 {
		return items, nil
	}
	raw, err := loadTaskTemplatesRaw(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func visibleTaskTemplateTypeIDs(ctx context.Context, access planAccess) (map[string]bool, error) {
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT id FROM entity_types WHERE tenant_id = $1 AND project_id = $2
		AND (NOT $4::boolean OR visibility = 'project')
		AND (cardinality(read_group_ids) = 0 OR `+authzsql.ActivePermissionGroup(authzsql.Ref("entity_types.tenant_id"), authzsql.Ref("entity_types.project_id"), authzsql.Param(3), authzsql.UnqualifiedGroupIDsColumn())+`)`, access.actor.TenantID(), access.projectID, access.memberID(), access.actor.IsApplication())
	types, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool, len(types))
	for _, id := range types {
		visible[id] = true
	}
	return visible, nil
}

func loadVisibleTaskTemplates(ctx context.Context, access planAccess, revision int64) ([]configmodel.TaskTemplate, error) {
	items, err := loadTaskTemplates(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || access.admin {
		return items, nil
	}
	visible, err := visibleTaskTemplateTypeIDs(ctx, access)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(template configmodel.TaskTemplate) bool {
		return !visible[template.ParentTypeID] || slices.ContainsFunc(template.Items, func(item configmodel.TaskTemplateItem) bool {
			return !visible[item.TypeID] || (access.actor.IsApplication() && item.AssigneeRoleID != "")
		})
	}), nil
}

func (access planAccess) canReadTaskTemplateSelector(ctx context.Context, parent workitemmodel.Record, fieldID string, lock bool) (bool, error) {
	if access.admin {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, parent.TypeID)
	if err != nil {
		return false, err
	}
	field, exists := fields[fieldID]
	if !exists {
		return false, nil
	}
	return access.allowsField(ctx, parent, field.read, lock)
}

func (access planAccess) projectFieldValues(ctx context.Context, record workitemmodel.Record, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if access.admin || len(values) == 0 {
		return values, nil
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return nil, err
	}
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		if readable[id] {
			result[id] = value
		}
	}
	return result, nil
}

// TaskTemplateCatalog returns the caller-visible task templates and availability flags for one project.
func (s *Service) TaskTemplateCatalog(ctx context.Context, actor planningbiz.Actor, projectID string) (planningbiz.TaskTemplateCatalog, error) {
	var catalog planningbiz.TaskTemplateCatalog
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, err := projectRevisionForScope(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		if err != nil {
			return err
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		items, err := loadVisibleTaskTemplates(ctx, access, revision)
		if err != nil {
			return err
		}
		catalog = planningbiz.TaskTemplateCatalog{Items: items, ConfigRevision: revision}
		if len(items) == 0 {
			return nil
		}
		disabledTypes, err := loadDisabledProjectTypes(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		var definition *configmodel.ProjectDefinition
		for i := range items {
			if condition := items[i].CreateCondition; condition != nil {
				allowed, err := access.canReadTaskTemplateSelector(ctx, workitemmodel.Record{TypeID: items[i].ParentTypeID}, condition.FieldID, false)
				if err != nil {
					return err
				}
				if !allowed {
					items[i].CreateCondition = nil
				}
			}
			unavailable := configmodel.HasDisabledTaskTemplateTarget(items[i], disabledTypes)
			for j := range items[i].Items {
				entry := &items[i].Items[j]
				draft := workitemmodel.Record{TypeID: entry.TypeID}
				presets := entry.Values
				if !access.admin {
					entry.ResourceID = ""
				}
				entry.Values, err = access.projectFieldValues(ctx, draft, entry.Values)
				if err != nil {
					return err
				}
				if !access.admin && len(entry.InputFieldIDs) != 0 {
					fields, err := access.fieldPolicies(ctx, entry.TypeID)
					if err != nil {
						return err
					}
					allowedIDs := make([]string, 0, len(entry.InputFieldIDs))
					for _, id := range entry.InputFieldIDs {
						field, exists := fields[id]
						if !exists {
							continue
						}
						allowed, err := access.allowsFieldWrite(ctx, draft, field, false)
						if err != nil {
							return err
						}
						if allowed {
							allowedIDs = append(allowedIDs, id)
						}
					}
					if !unavailable && len(allowedIDs) != len(entry.InputFieldIDs) {
						if definition == nil {
							loaded, err := loadProjectDefinitionSnapshot(ctx, tx, actor.TenantID(), projectID, revision)
							if err != nil {
								return err
							}
							definition = &loaded
						}
						unavailable = hasBlockedTaskTemplateInput(*definition, *entry, presets, allowedIDs)
					}
					entry.InputFieldIDs = allowedIDs
				}
			}
			if unavailable {
				catalog.UnavailableTemplateIDs = append(catalog.UnavailableTemplateIDs, items[i].ID)
			}
		}
		return nil
	})
	return catalog, err
}

func loadDisabledProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (map[string]bool, error) {
	_qRows, _qErr := tx.QueryContext(ctx, `SELECT id FROM entity_types WHERE (tenant_id, project_id) = ($1, $2) AND disabled`, tenantID, projectID)
	ids, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	disabled := make(map[string]bool, len(ids))
	for _, id := range ids {
		disabled[id] = true
	}
	return disabled, nil
}

func definitionRecordForm(config configmodel.ProjectDefinition, formID string) *configmodel.ProjectForm {
	if formID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == formID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

func hasBlockedTaskTemplateInput(definition configmodel.ProjectDefinition, entry configmodel.TaskTemplateItem, presets map[string]json.RawMessage, allowed []string) bool {
	var formFields map[string]configmodel.ProjectFormField
	values := make(map[string]json.RawMessage, len(presets))
	kind, err := workitemmodel.ConfiguredProjectType(definition, entry.TypeID)
	if err != nil {
		return true
	}
	fields := workitemmodel.ProjectTypeFields(definition, kind)
	for _, binding := range kind.FieldBindings {
		values[binding.FieldID] = binding.DefaultValue
	}
	if form := definitionRecordForm(definition, kind.CreateFormID); form != nil {
		formFields = indexBy(form.Fields, func(field configmodel.ProjectFormField) string { return field.FieldID })
	}
	maps.Copy(values, presets)
	return slices.ContainsFunc(entry.InputFieldIDs, func(id string) bool {
		if slices.Contains(allowed, id) {
			return false
		}
		if len(presets[id]) > 0 {
			return true
		}
		field, formField := fields[id], formFields[id]
		if !workitemmodel.RecordFormFieldVisible(formField, values) {
			return false
		}
		condition := formField.RequiredWhen
		requiredByCondition := condition != nil && !slices.Contains(allowed, condition.FieldID) && workitemmodel.ProjectFormConditionMatches(condition, values)
		return (field.Required || formField.Required || requiredByCondition) && !workitemmodel.RecordFormHasRequiredValue(field, values[id])
	})
}

// ApplyTaskTemplate instantiates a task template's child tasks, links, dependencies, and date rules under one parent record.
func (s *Service) ApplyTaskTemplate(ctx context.Context, actor planningbiz.Actor, projectID, recordID, templateID string, input planningbiz.ApplyTaskTemplateInput) (planningbiz.ApplyTaskTemplateResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	input, err := normalizeTaskTemplateInput(actor, input)
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	digest, err := taskTemplateRequestDigest(input)
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	var result planningbiz.ApplyTaskTemplateResult
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, revision int64) error {
		access, err := s.loadPlanWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, actor.IsApplication()); err != nil {
			return err
		}
		var previousHash, previousResponse []byte
		var canReplay bool
		err = tx.QueryRowContext(ctx, `SELECT applied.request_hash, applied.response,
			CASE WHEN $5 <> '' THEN COALESCE(origin.actor_installation_id = $5, false)
				WHEN origin.details @> '{"hasRuntimeValues":true}'::jsonb THEN COALESCE(origin.actor_member_id = $6, false)
				ELSE true END
			FROM task_template_applications applied
			LEFT JOIN LATERAL (
				SELECT actor_member_id, actor_installation_id, details FROM audit_events
				WHERE (tenant_id, project_id, resource_type, resource_id) =
					(applied.tenant_id, applied.project_id, 'task_template_application', applied.id)
				AND event_type = 'task_template.applied'
				ORDER BY occurred_at DESC LIMIT 1
			) origin ON true
			WHERE applied.tenant_id = $1 AND applied.project_id = $2 AND applied.parent_id = $3 AND applied.template_id = $4`,
			actor.TenantID(), projectID, recordID, templateID, actor.InstallationID(), actor.MemberID()).
			Scan(&previousHash, &previousResponse, &canReplay)
		if err == nil {
			if err := checkTaskTemplateReplayNodeAccess(ctx, access, recordID, templateID, true); err != nil {
				return err
			}
			if !canReplay {
				return taskTemplateAlreadyApplied()
			}
			var previous planningbiz.ApplyTaskTemplateResult
			if err := json.Unmarshal(previousResponse, &previous); err != nil {
				return err
			}
			result.Items = make([]workitemmodel.Record, 0, len(previous.Items))
			result.CalendarRevision = previous.CalendarRevision
			pipeline, err := access.requireWorkItemPipeline()
			if err != nil {
				return err
			}
			accessCtx := access.workItemAccess()
			for _, receipt := range previous.Items {
				record, err := pipeline.ProjectRecordReplayTx(ctx, tx, accessCtx, receipt, actor.IsApplication(), "")
				if err != nil {
					return err
				}
				result.Items = append(result.Items, record)
			}
			if !bytes.Equal(previousHash, digest[:]) {
				return taskTemplateAlreadyApplied()
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != revision {
			return conflict("stale_config_revision", "项目配置已更新，请重新加载任务模板预览后再套用")
		}
		parent, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		templates, err := loadVisibleTaskTemplates(ctx, access, revision)
		if err != nil {
			return err
		}
		template, found := indexBy(templates, func(item configmodel.TaskTemplate) string { return item.ID })[templateID]
		if !found {
			return taskTemplateNotFound()
		}
		if err := access.checkExpectedRoleDefaultsRevision(ctx, input.ExpectedRoleDefaultsRevision); err != nil {
			return err
		}
		result, err = applyTaskTemplateInTransaction(ctx, access, parent, revision, template, input, digest, false)
		return err
	})
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	return result, nil
}

func taskTemplateRequestDigest(input planningbiz.ApplyTaskTemplateInput) ([32]byte, error) {
	input.ExpectedConfigRevision = nil
	input.ExpectedRoleDefaultsRevision = nil
	input.ExpectedCalendarRevision = nil
	input.ExpectedBusinessLineDirectoryRevision = nil
	body, err := json.Marshal(input)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(body), nil
}

func taskTemplateNotFound() error {
	return planningbiz.Missing("task_template_not_found", "任务模板不存在或已从项目配置移除")
}

func taskTemplateAlreadyApplied() error {
	return conflict("task_template_already_applied", "此工作项已应用该任务模板，无法重复应用")
}

func invalidTaskTemplateItemValues() error {
	return planningbiz.Invalid("invalid_task_template_item_values", "每个子任务须填写 1 至 80 个模板允许的字段，字段值不能为 null")
}

func normalizeTaskTemplateItemAssignments(input map[string]TaskTemplateItemAssignments) (map[string]TaskTemplateItemAssignments, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 50 {
		return nil, planningbiz.Invalid("invalid_task_template_item_assignments", "最多为 50 个模板子任务设置人员")
	}
	result := make(map[string]TaskTemplateItemAssignments, len(input))
	for id, assignment := range input {
		if !configIdentifier.MatchString(id) {
			return nil, planningbiz.Invalid("invalid_task_template_item_assignments", "子任务标识无效")
		}
		if assignment.AssigneeIDs != nil {
			for _, memberID := range *assignment.AssigneeIDs {
				if !configIdentifier.MatchString(memberID) {
					return nil, planningbiz.Invalid("invalid_assignee", "执行人员标识无效")
				}
			}
			assignees, err := workitemmodel.NormalizeAssignees(*assignment.AssigneeIDs)
			if err != nil {
				return nil, err
			}
			assignment.AssigneeIDs = &assignees
		}
		roles, err := workitemmodel.NormalizeRecordRoles(assignment.RoleAssignments)
		if err != nil {
			return nil, err
		}
		assignment.RoleAssignments = roles
		result[id] = assignment
	}
	return result, nil
}

func normalizeTaskTemplateInput(actor planningbiz.Actor, input planningbiz.ApplyTaskTemplateInput) (planningbiz.ApplyTaskTemplateInput, error) {
	if actor.IsApplication() && (input.AssigneeIDs != nil || input.ItemAssignments != nil) {
		return planningbiz.ApplyTaskTemplateInput{}, applicationOperationForbidden()
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return planningbiz.ApplyTaskTemplateInput{}, planningbiz.Invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	if input.ExpectedRoleDefaultsRevision != nil && *input.ExpectedRoleDefaultsRevision < 0 {
		return planningbiz.ApplyTaskTemplateInput{}, planningbiz.Invalid("invalid_revision", "预期角色默认人员修订号须为非负整数")
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected < 0 {
		return planningbiz.ApplyTaskTemplateInput{}, planningbiz.Invalid("invalid_revision", "预期业务线目录修订号须为非负整数")
	}
	if err := planningmodel.ValidateTaskTemplateScheduleOptions(input.AnchorDate, input.ScheduleDirection, input.ExpectedCalendarRevision); err != nil {
		return planningbiz.ApplyTaskTemplateInput{}, err
	}
	var err error
	input.AssigneeIDs, err = workitemmodel.NormalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return planningbiz.ApplyTaskTemplateInput{}, err
	}
	input.ItemAssignments, err = normalizeTaskTemplateItemAssignments(input.ItemAssignments)
	if err != nil {
		return planningbiz.ApplyTaskTemplateInput{}, err
	}
	if len(input.ItemValues) > 50 {
		return planningbiz.ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
	}
	for id, fields := range input.ItemValues {
		if !configIdentifier.MatchString(id) || len(fields) == 0 || len(fields) > 80 {
			return planningbiz.ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
		}
		for fieldID, value := range fields {
			if !configIdentifier.MatchString(fieldID) || !workitemmodel.ValidFieldJSON(value) || workitemmodel.RecordValueCleared(value) {
				return planningbiz.ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
			}
		}
	}
	if len(input.ItemValues) == 0 {
		input.ItemValues = nil
	}
	return input, nil
}

func validateTaskTemplateInput(template configmodel.TaskTemplate, input planningbiz.ApplyTaskTemplateInput) error {
	items := indexBy(template.Items, func(item configmodel.TaskTemplateItem) string { return item.ID })
	for id := range input.ItemAssignments {
		if items[id].ID == "" {
			return planningbiz.Invalid("invalid_task_template_item_assignments", "子任务指派须引用当前任务模板中的子任务标识")
		}
	}
	for id, values := range input.ItemValues {
		item := items[id]
		if item.ID == "" {
			return invalidTaskTemplateItemValues()
		}
		for fieldID := range values {
			if !slices.Contains(item.InputFieldIDs, fieldID) {
				return invalidTaskTemplateItemValues()
			}
		}
	}
	return nil
}

func validateTaskTemplateInitialStatus(item configmodel.TaskTemplateItem, statuses []configmodel.WorkflowStatus, initialStatusID string) error {
	if len(item.DependsOn) != 0 {
		category := ""
		for _, status := range statuses {
			if status.ID == initialStatusID {
				category = status.Category
				break
			}
		}
		if category != "todo" {
			return planningbiz.Invalid("invalid_task_template_dependency", "存在前置任务的子任务须以待开始状态创建")
		}
	}
	return nil
}

func normalizeSchedule(schedule *planningbiz.Schedule) (*planningbiz.Schedule, error) {
	if schedule == nil {
		return nil, nil
	}
	if schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
		return nil, nil
	}
	if !validSchedule(schedule) {
		return nil, planningbiz.Invalid("invalid_schedule", "计划日期格式须为 YYYY-MM-DD、截止日期不得早于开始日期，预计工时须为 0 至 1000000 分钟")
	}
	return planningmodel.CloneSchedule(schedule), nil
}

func applyTaskTemplateInTransaction(ctx context.Context, access planAccess, parent workitemmodel.Record, revision int64, template configmodel.TaskTemplate, input planningbiz.ApplyTaskTemplateInput, digest [32]byte, newParent bool) (planningbiz.ApplyTaskTemplateResult, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if template.ParentTypeID != parent.TypeID {
		return planningbiz.ApplyTaskTemplateResult{}, planningbiz.Invalid("task_template_parent_type", "此任务模板不适用于该工作项类型")
	}
	if !newParent && template.ChangesParentPlan() {
		var err error
		ctx, err = authorizePlanTopology(ctx, tx, actor, true)
		if err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
	}
	if err := validateTaskTemplateParentWorkflow(ctx, access, parent, template, !newParent); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	parentAffected := template.TargetsParentNode()
	if err := validateTaskTemplateInput(template, input); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	if err := pipeline.CheckTaskTemplateBusinessLineDirectoryTx(ctx, tx, actor.TenantID(), projectID, input.ExpectedBusinessLineDirectoryRevision); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	var calendarRevision *int64
	var schedules []TaskTemplateScheduleItem
	if input.ScheduleDirection != "" {
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, actor.TenantID())
		if err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
		if expected := input.ExpectedCalendarRevision; expected != nil && *expected != calendar.Revision {
			return planningbiz.ApplyTaskTemplateResult{}, conflict("stale_work_calendar_revision", "工作日日历已更新，请重新预览排期")
		}
		schedules, err = planTaskTemplateSchedule(ctx, calendar, template, planningbiz.TaskTemplateScheduleInput{
			AnchorDate: input.AnchorDate, ScheduleDirection: input.ScheduleDirection,
		})
		if err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
		calendarRevision = &calendar.Revision
	}
	items, err := instantiateTaskTemplate(ctx, access, parent, revision, template, input, schedules, newParent)
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected == 0 {
		if err := pipeline.CheckTaskTemplateBusinessLineDirectoryTx(ctx, tx, actor.TenantID(), projectID, expected); err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
	}
	if parentAffected && !newParent {
		if err := bumpPlanDependencyRevision(ctx, access, &parent); err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
	}
	if parentAffected {
		if err := reconcileRecordNodeStartAttempts(ctx, access, parent.ID, true); err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
	}
	var changed map[string]bool
	if !newParent {
		seeds := make([]string, 0, len(items)+1)
		seeds = append(seeds, parent.ID)
		for _, item := range items {
			seeds = append(seeds, item.ID)
		}
		changed, err = pipeline.ReconcileDeliverableAutomaticNodesTx(ctx, tx, workItemActor(actor), projectID, seeds...)
		if err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
	}
	result := planningbiz.ApplyTaskTemplateResult{Items: make([]workitemmodel.Record, 0, len(items)), CalendarRevision: calendarRevision}
	receipt := taskTemplateApplicationReceipt{ApplyTaskTemplateResult: planningbiz.ApplyTaskTemplateResult{
		Items: make([]workitemmodel.Record, 0, len(items)), CalendarRevision: calendarRevision,
	}}
	receipt.ScheduleRuleNodes = configmodel.TaskTemplateScheduleRuleNodeIDs(template.ScheduleRules)
	if len(receipt.ScheduleRuleNodes) != 0 || slices.ContainsFunc(template.Items, func(item configmodel.TaskTemplateItem) bool { return item.OwnerNodeID != "" }) {
		pin, err := loadTaskTemplateOwnerNodeWorkflow(ctx, access, parent.ID)
		if err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
		receipt.OwnerNodeWorkflow = &pin
	}
	taskIDs := make([]string, 0, len(items))
	for i, item := range items {
		if len(changed) != 0 {
			item, err = findRecord(ctx, tx, actor.TenantID(), projectID, item.ID)
			if err != nil {
				return planningbiz.ApplyTaskTemplateResult{}, err
			}
		}
		if err := access.requireVisible(ctx, item.ID); err != nil {
			return planningbiz.ApplyTaskTemplateResult{}, err
		}
		items[i] = item
		result.Items = append(result.Items, item)
		taskIDs = append(taskIDs, item.ID)
	}
	if err := access.projectRecords(ctx, result.Items); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	for i, item := range result.Items {
		receipt.Items = append(receipt.Items, pipeline.RecordReceipt(item, items[i].Values))
	}
	response, err := json.Marshal(receipt)
	if err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	id := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_template_applications
		(tenant_id, project_id, parent_id, template_id, id, config_revision, request_hash, response)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		actor.TenantID(), projectID, parent.ID, template.ID, id, revision, digest[:], string(response)); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	if err := insertTaskTemplateScheduleRules(ctx, access, parent, template, items); err != nil {
		return planningbiz.ApplyTaskTemplateResult{}, err
	}
	details := map[string]any{"parentId": parent.ID, "templateId": template.ID, "taskIds": taskIDs, "configRevision": revision}
	if calendarRevision != nil {
		details["calendarRevision"] = *calendarRevision
		details["scheduleDirection"] = input.ScheduleDirection
	}
	if len(input.ItemValues) != 0 {
		details["hasRuntimeValues"] = true
	}
	err = access.appendEvent(ctx, "task_template.applied", "task_template_application", id, 1, details)
	return result, err
}

func instantiateTaskTemplate(ctx context.Context, access planAccess, parent workitemmodel.Record, revision int64, template configmodel.TaskTemplate, input planningbiz.ApplyTaskTemplateInput, schedules []TaskTemplateScheduleItem, newParent bool) ([]workitemmodel.Record, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	inherited, err := activeTaskTemplateRoleAssignees(ctx, tx, actor, projectID, parent, template, input)
	if err != nil {
		return nil, err
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return nil, err
	}
	accessCtx := access.workItemAccess()
	items := make([]workitemmodel.Record, 0, len(template.Items))
	ids := make(map[string]string, len(template.Items))
	var staged []workitemmodel.StagedRecordCreation
	if slices.ContainsFunc(template.Items, func(item configmodel.TaskTemplateItem) bool { return len(item.InitialLinks) != 0 }) {
		staged = make([]workitemmodel.StagedRecordCreation, 0, len(template.Items))
	}
	for i, entry := range template.Items {
		requestedSchedule := planningbiz.Schedule{StartDate: input.AnchorDate, EstimateMinutes: entry.EstimateMinutes}
		if schedules != nil {
			requestedSchedule = schedules[i].Schedule
		}
		schedule, err := normalizeSchedule(&requestedSchedule)
		if err != nil {
			return nil, err
		}
		values := make(map[string]json.RawMessage, len(entry.Values)+len(input.ItemValues[entry.ID]))
		maps.Copy(values, entry.Values)
		maps.Copy(values, input.ItemValues[entry.ID])
		assignment := input.ItemAssignments[entry.ID]
		assignees := input.AssigneeIDs
		if assignment.AssigneeIDs != nil {
			assignees = *assignment.AssigneeIDs
		} else if members := inherited[entry.AssigneeRoleID]; len(members) != 0 {
			assignees = members
		}
		req := workitemmodel.CreateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: revision,
			InitialValues:  entry.Values,
			Input: workitemmodel.CreateWorkItemInput{
				TypeID: entry.TypeID, Title: entry.Title, Values: values, OwnerID: parent.ID, OwnerNodeID: entry.OwnerNodeID, WorkflowID: entry.WorkflowID,
				AssigneeIDs: assignees, RoleAssignments: assignment.RoleAssignments, Schedule: workItemSchedule(schedule),
			},
			TaskTemplateBaseDuration: entry.DurationWorkdays,
			TaskTemplateNewParent:    newParent,
		}
		var record workitemmodel.Record
		if staged != nil {
			creation, err := pipeline.StageRecordCreationTx(ctx, tx, req, false)
			if err != nil {
				return nil, err
			}
			staged = append(staged, creation)
			record = creation.Record
		} else {
			created, err := pipeline.CreateRecordTx(ctx, tx, req)
			if err != nil {
				return nil, err
			}
			record = created
		}
		if err := validateTaskTemplateInitialStatus(entry, record.Workflow.Statuses, record.Status); err != nil {
			return nil, err
		}
		ids[entry.ID] = record.ID
		items = append(items, record)
	}
	if staged != nil {
		if err := finishLinkedTaskTemplate(ctx, access, pipeline, accessCtx, parent.ID, newParent, template.Items, ids, staged); err != nil {
			return nil, err
		}
	}
	for i, entry := range template.Items {
		for _, before := range entry.DependsOn {
			item := &items[i]
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, schedule_linked)
				VALUES ($1, $2, $3, $4, $5)`, actor.TenantID(), projectID, item.ID, ids[before], entry.ScheduleLinksPredecessor(before)); err != nil {
				return nil, err
			}
			item.PredecessorIDs = append(item.PredecessorIDs, ids[before])
		}
		slices.Sort(items[i].PredecessorIDs)
	}
	if err := insertTaskTemplateNodeDependencies(ctx, tx, actor.TenantID(), projectID, parent, template, items, newParent); err != nil {
		return nil, err
	}
	return items, nil
}

func finishLinkedTaskTemplate(ctx context.Context, access planAccess, pipeline workitemtx.RecordPipeline, accessCtx workitemmodel.AccessContext, parentID string, newParent bool, items []configmodel.TaskTemplateItem, ids map[string]string, staged []workitemmodel.StagedRecordCreation) error {
	newRecords := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		newRecords[id] = struct{}{}
	}
	var links []workitemmodel.Link
	for _, item := range items {
		for _, link := range item.InitialLinks {
			peer := parentID
			if link.TargetItemID != "" {
				peer = ids[link.TargetItemID]
				if peer == "" {
					return planningbiz.Invalid("invalid_task_template_initial_links", "工序「"+item.Title+"」关联目标工序不存在")
				}
			}
			links = append(links, workitemmodel.DirectedInitialLink(link.RelationID, link.Direction, ids[item.ID], peer))
		}
	}
	var newParentID string
	if newParent {
		newParentID = parentID
	}
	inserted, err := pipeline.InsertInitialRecordLinksTx(ctx, access.tx, accessCtx, links, newRecords, newParentID, 0)
	if err != nil {
		return err
	}
	for _, creation := range staged {
		if err := access.requireRecordAudienceAfterWrite(ctx, creation.Record.ID); err != nil {
			return err
		}
	}
	for _, creation := range staged {
		if err := pipeline.FinishRecordCreationTx(ctx, access.tx, accessCtx, creation, false); err != nil {
			return err
		}
	}
	for _, link := range inserted {
		resourceID := eventmodel.RecordLinkResourceID(access.actor.TenantID(), access.projectID, link.RelationID, link.SourceID, link.TargetID)
		if err := access.appendEvent(ctx, "work_item.linked", "record_link", resourceID, 0, link); err != nil {
			return err
		}
	}
	return nil
}

func activeTaskTemplateRoleAssignees(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, parent workitemmodel.Record, template configmodel.TaskTemplate, input planningbiz.ApplyTaskTemplateInput) (map[string][]string, error) {
	if actor.IsApplication() || len(parent.RoleAssignments) == 0 {
		return nil, nil
	}
	roleIDs := make(map[string]bool)
	for _, item := range template.Items {
		id := item.AssigneeRoleID
		if len(parent.RoleAssignments[id]) != 0 && input.ItemAssignments[item.ID].AssigneeIDs == nil {
			roleIDs[id] = true
		}
	}
	if len(roleIDs) == 0 {
		return nil, nil
	}
	assignments := make(map[string][]string, len(roleIDs))
	rows, err := tx.QueryContext(ctx, `SELECT assigned.role_id, assigned.member_id
		FROM record_role_assignments assigned
		JOIN project_members pm ON (pm.tenant_id, pm.project_id, pm.member_id) =
			(assigned.tenant_id, assigned.project_id, assigned.member_id)
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id) = ($1, $2, $3)
		AND assigned.role_id = ANY($4::text[]) AND tm.disabled_at IS NULL
		ORDER BY assigned.role_id, assigned.member_id`, actor.TenantID(), projectID, parent.ID, slices.Collect(maps.Keys(roleIDs)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var roleID, memberID string
		if err := rows.Scan(&roleID, &memberID); err != nil {
			return nil, err
		}
		assignments[roleID] = append(assignments[roleID], memberID)
	}
	return assignments, rows.Err()
}

func validateTaskTemplateOwnerNodeAccess(ctx context.Context, access planAccess, parent workitemmodel.Record, template configmodel.TaskTemplate) error {
	checked := make(map[string]bool)
	for _, item := range template.Items {
		nodeID := item.OwnerNodeID
		if nodeID == "" || checked[nodeID] {
			continue
		}
		if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, true); err != nil {
			return err
		}
		checked[nodeID] = true
	}
	return nil
}

func loadTaskTemplateOwnerNodeWorkflow(ctx context.Context, access planAccess, parentID string) (planningmodel.TaskTemplateOwnerNodeWorkflow, error) {
	var pin planningmodel.TaskTemplateOwnerNodeWorkflow
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(r.flow_key,''),COALESCE(r.flow_config_revision,0),`+planningtx.RecordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL`,
		access.actor.TenantID(), access.projectID, parentID).Scan(&pin.ID, &pin.Revision, &pin.Epoch)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (pin.ID == "" || pin.Revision < 1)) {
		return planningmodel.TaskTemplateOwnerNodeWorkflow{}, recordNodeTaskNotFound()
	}
	return pin, err
}

func checkTaskTemplateReplayNodeAccess(ctx context.Context, access planAccess, parentID, templateID string, requireUpdate bool) error {
	var rawNodes, rawScheduleRuleNodes, rawPin []byte
	err := access.tx.QueryRowContext(ctx, `SELECT jsonb_path_query_array(config.snapshot,
		'$.taskTemplates[*] ? (@.id == $templateID).items[*].ownerNodeId',jsonb_build_object('templateID',$4::text)),
		applied.response->'scheduleRuleNodes', applied.response->'ownerNodeWorkflow'
		FROM task_template_applications applied JOIN project_config_revisions config
		ON (config.tenant_id,config.project_id,config.revision)=(applied.tenant_id,applied.project_id,applied.config_revision)
		WHERE (applied.tenant_id,applied.project_id,applied.parent_id,applied.template_id)=($1,$2,$3,$4)`,
		access.actor.TenantID(), access.projectID, parentID, templateID).Scan(&rawNodes, &rawScheduleRuleNodes, &rawPin)
	if errors.Is(err, sql.ErrNoRows) {
		return recordNodeTaskNotFound()
	}
	if err != nil {
		return err
	}
	var nodeIDs []string
	if err := json.Unmarshal(rawNodes, &nodeIDs); err != nil {
		return recordNodeTaskNotFound()
	}
	var scheduleRuleNodes []string
	if len(rawScheduleRuleNodes) != 0 {
		if err := json.Unmarshal(rawScheduleRuleNodes, &scheduleRuleNodes); err != nil {
			return recordNodeTaskNotFound()
		}
	}
	if len(nodeIDs) == 0 && len(scheduleRuleNodes) == 0 && len(rawPin) == 0 {
		return nil
	}
	var original planningmodel.TaskTemplateOwnerNodeWorkflow
	if err := json.Unmarshal(rawPin, &original); err != nil || len(nodeIDs)+len(scheduleRuleNodes) == 0 || original.ID == "" || original.Revision < 1 {
		return recordNodeTaskNotFound()
	}
	current, err := loadTaskTemplateOwnerNodeWorkflow(ctx, access, parentID)
	if err != nil {
		return err
	}
	if current != original {
		return recordNodeTaskNotFound()
	}
	parent, err := findRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, parentID)
	if err != nil {
		return err
	}
	slices.Sort(nodeIDs)
	for _, nodeID := range slices.Compact(nodeIDs) {
		if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, false); err != nil {
			return err
		}
	}
	if len(scheduleRuleNodes) != 0 {
		reader, err := access.requireWorkItemNodeReads()
		if err != nil {
			return err
		}
		flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, parent.ID)
		if err != nil {
			return err
		}
		if flow == nil || flow.NodeFlow == nil {
			return recordNodeTaskNotFound()
		}
		nodes := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
		for _, nodeID := range scheduleRuleNodes {
			if nodes[nodeID].ID == "" {
				return recordNodeTaskNotFound()
			}
			if err := authorizeTaskTemplateScheduleRuleNode(ctx, access, parent, nodes[nodeID]); err != nil {
				return err
			}
		}
	}
	if requireUpdate {
		return requireRecordTaskNodeUpdate(ctx, access, parent)
	}
	return nil
}

func validateTaskTemplateParentWorkflow(ctx context.Context, access planAccess, parent workitemmodel.Record, template configmodel.TaskTemplate, requireUpdate bool) error {
	if !template.MatchesParentWorkflow(parent.WorkflowID) {
		return conflict("task_template_parent_workflow_mismatch", "此任务模板不适用于父工作项实际采用的流程")
	}
	if requireUpdate {
		if err := requireRecordMutable(parent); err != nil {
			return err
		}
		if template.TargetsParentNode() || len(template.ScheduleRules) > 0 {
			action, err := access.loadRecordActionAccess(ctx, parent.ID)
			if err != nil {
				return err
			}
			if err := action.requireUpdate(ctx, access, parent, access.writing); err != nil {
				return err
			}
		}
	}
	dateRuleNodes := configmodel.TaskTemplateScheduleRuleNodeIDs(template.ScheduleRules)
	if len(template.NodeDependencies) == 0 && len(dateRuleNodes) == 0 {
		return nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, parent.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return conflict("task_template_parent_workflow_mismatch", "父工作项实际采用的版本不包含任务模板所需的节点流程")
	}
	nodes := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	for _, edge := range template.NodeDependencies {
		if _, exists := nodes[edge.NodeID]; !exists {
			return conflict("task_template_parent_node_not_found", "父工作项实际采用的流程版本缺少任务模板所需的节点")
		}
	}
	for _, nodeID := range dateRuleNodes {
		node, exists := nodes[nodeID]
		if !exists {
			return conflict("task_template_parent_node_not_found", "父工作项实际采用的流程版本缺少任务模板所需的节点")
		}
		if err := authorizeTaskTemplateScheduleRuleNode(ctx, access, parent, node); err != nil {
			return err
		}
	}
	return nil
}

func authorizeTaskTemplateScheduleRuleNode(ctx context.Context, access planAccess, parent workitemmodel.Record, node configmodel.ProjectWorkflowNode) error {
	if node.Restricted && node.Completion != workitemmodel.AutomaticNodeCompletion {
		return validateRecordTaskOwnerNode(ctx, access, parent, node.ID, false)
	}
	return nil
}

func insertTaskTemplateNodeDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID string, parent workitemmodel.Record, template configmodel.TaskTemplate, children []workitemmodel.Record, newParent bool) error {
	if len(template.NodeDependencies) == 0 {
		return nil
	}
	byItemID := make(map[string]workitemmodel.Record, len(children))
	for index, item := range template.Items {
		byItemID[item.ID] = children[index]
	}
	for _, rule := range template.NodeDependencies {
		child, ok := byItemID[rule.TaskItemID]
		if !ok {
			return planningbiz.Invalid("invalid_task_template_node_dependency", "节点依赖所引用的模板子任务不存在")
		}
		node := planningmodel.PlanActivityEndpoint{RecordID: parent.ID, NodeID: rule.NodeID}
		task := planningmodel.PlanActivityEndpoint{RecordID: child.ID}
		target, predecessor, dependent := task, node, child
		if rule.Direction == taskTemplateTaskBeforeNode {
			target, predecessor, dependent = node, task, parent
		}
		if !newParent {
			cycle, err := planDependencyCycle(ctx, tx, tenantID, projectID, target, []planningmodel.PlanActivityEndpoint{predecessor})
			if err != nil {
				return err
			}
			if cycle {
				return conflict("plan_activity_dependency_cycle", "任务模板依赖与当前计划会形成循环")
			}
		}
		if err := validatePlanActivityBoundaries(ctx, tx, tenantID, projectID, dependent.ID, statusCategory(dependent.Workflow, dependent.Status), target.NodeID,
			[]planningmodel.PlanActivityEdge{{Predecessor: predecessor, Kind: rule.Kind}}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind, schedule_linked)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tenantID, projectID, parent.ID,
			target.RecordID, target.NodeID, predecessor.RecordID, predecessor.NodeID, rule.Kind, scheduleLinkEnabled(rule.ScheduleLinked)); err != nil {
			return err
		}
	}
	return nil
}

func insertTaskTemplateScheduleRules(ctx context.Context, access planAccess, parent workitemmodel.Record, template configmodel.TaskTemplate, children []workitemmodel.Record) error {
	if len(template.ScheduleRules) == 0 {
		return nil
	}
	tenantID, projectID, tx := access.actor.TenantID(), access.projectID, access.tx
	items := make(map[string]string, len(children))
	for index, item := range template.Items {
		items[item.ID] = children[index].ID
	}
	resolve := func(endpoint configmodel.TaskTemplateScheduleEndpoint) string {
		if endpoint.NodeID != "" {
			return parent.ID
		}
		return items[endpoint.TaskItemID]
	}
	type storedRule struct {
		SourceID   string `json:"source_id"`
		SourceNode string `json:"source_node"`
		SourceDate string `json:"source_date"`
		TargetID   string `json:"target_id"`
		TargetNode string `json:"target_node"`
		TargetDate string `json:"target_date"`
		Offset     int    `json:"offset_workdays"`
	}
	materialized := make([]storedRule, 0, len(template.ScheduleRules))
	for _, rule := range template.ScheduleRules {
		sourceID, targetID := resolve(rule.Source), resolve(rule.Target)
		if sourceID == "" || targetID == "" {
			return planningbiz.Invalid("invalid_task_template_schedule_rule", "日期规则所引用的模板子任务不存在")
		}
		materialized = append(materialized, storedRule{
			SourceID: sourceID, SourceNode: rule.Source.NodeID, SourceDate: rule.SourceDate,
			TargetID: targetID, TargetNode: rule.Target.NodeID, TargetDate: rule.TargetDate, Offset: rule.OffsetWorkdays,
		})
	}
	raw, err := json.Marshal(materialized)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO record_plan_template_date_rules
		(tenant_id, project_id, parent_id, template_id, source_id, source_node_id, source_date,
		 target_id, target_node_id, target_date, offset_workdays, flow_key, flow_config_revision, workflow_epoch)
		SELECT r.tenant_id, r.project_id, r.id, $4, source.id, rule.source_node, rule.source_date,
		 target.id, rule.target_node, rule.target_date, rule.offset_workdays,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN r.flow_key END,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN r.flow_config_revision END,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN `+planningtx.RecordWorkflowEpochForRecordSQL+` END
		FROM records r CROSS JOIN jsonb_to_recordset($5::jsonb) AS rule(source_id uuid, source_node text, source_date text,
		 target_id uuid, target_node text, target_date text, offset_workdays integer)
		JOIN records source ON (source.tenant_id, source.project_id, source.id) = (r.tenant_id, r.project_id, rule.source_id)
		JOIN records target ON (target.tenant_id, target.project_id, target.id) = (r.tenant_id, r.project_id, rule.target_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, parent.ID, template.ID, string(raw))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(materialized)) {
		return incompleteRecordPlanScheduleScope()
	}
	settings, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, parent.ID)
	if err != nil {
		return err
	}
	rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, parent, settings)
	if err != nil {
		return err
	}
	defaults, err := loadEffectiveRecordPlanDateRules(ctx, tx, tenantID, projectID, parent.ID, flow, nil)
	if err != nil {
		return err
	}
	if err := validateRecordPlanDateRuleGraph(ctx, access, parent.ID, rows, defaults); err != nil {
		return err
	}
	if settings.DateRules != nil && len(*settings.DateRules) > 0 {
		present := projectRecordPlanDateRules(rows, *settings.DateRules)
		if err := validateRecordPlanDateRuleGraph(ctx, access, parent.ID, rows, present); err != nil {
			return err
		}
	}
	settings.Revision++
	if err := insertRecordPlanRevision(ctx, access, parent.ID, settings); err != nil {
		return err
	}
	return access.appendEvent(ctx, "work_item.plan_updated", "work_item_plan", parent.ID, settings.Revision,
		map[string]any{"planRevision": settings.Revision, "recordRevision": parent.Revision})
}
