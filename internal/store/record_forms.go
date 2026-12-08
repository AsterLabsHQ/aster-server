package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/workitemkit"
)

type (
	RecordForm                   = workitemkit.RecordForm
	RecordBusinessLineCreateForm = workitemkit.RecordBusinessLineCreateForm
	RecordFormWorkflow           = workitemkit.RecordFormWorkflow
	RecordFormField              = workitemkit.RecordFormField
)

func visiblePlanTaskRoot(ctx context.Context, access recordAccess, recordID string) (string, error) {
	var rootID string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE owners(id, owner_id, path) AS (
		SELECT t.id,t.owner_id,ARRAY[t.id]
		FROM tasks t WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3)
		UNION ALL
		SELECT r.id,t.owner_id,owners.path||r.id
		FROM owners JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,owners.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.archived_at IS NULL AND NOT r.id=ANY(owners.path) AND cardinality(owners.path)<$6
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
	) SELECT id FROM owners WHERE owner_id IS NULL`, access.actor.TenantID, access.projectID, recordID,
		access.memberID(), access.admin, maxRecordPlanDescendants+1).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return rootID, err
}

type recordFormAccess struct {
	revision int64
	role     string
	canEdit  bool
}

func authorizeRecordForm(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, create bool) (int64, bool, error) {
	scope := ApplicationScopeWorkItemsRead
	if create {
		scope = ApplicationScopeWorkItemsWrite
	}
	access, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, scope, create)
	return access.revision, access.canEdit, err
}

func authorizeRecordFormAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID, scope string, create bool) (recordFormAccess, error) {
	if !actor.IsApplication() {
		_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
		if err == nil && create && role == "viewer" {
			err = &Error{Code: "project_read_only", Message: "当前成员没有项目写权限", Status: 403}
		}
		return recordFormAccess{revision: revision, role: role, canEdit: role != "viewer"}, err
	}
	revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope, false)
	if err != nil {
		return recordFormAccess{}, err
	}
	var canEdit bool
	if err := tx.QueryRowContext(ctx, `SELECT role = 'editor' FROM application_project_grants
		WHERE tenant_id = $1 AND project_id = $2 AND installation_id = $3`, actor.TenantID, projectID, actor.InstallationID).Scan(&canEdit); err != nil {
		return recordFormAccess{}, err
	}
	if create && !canEdit {
		return recordFormAccess{}, &Error{Code: "project_read_only", Message: "当前应用没有项目写权限", Status: 403}
	}
	if !create && canEdit {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsWrite, false); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "insufficient_scope" {
				return recordFormAccess{revision: revision}, nil
			}
			return recordFormAccess{}, err
		}
	}
	return recordFormAccess{revision: revision, canEdit: canEdit}, nil
}

func selectedDetailFormID(kind ProjectWorkItemType, memberID string, assignments map[string][]string, businessLineKey string) string {
	for _, variant := range kind.DetailFormVariants {
		if variant.BusinessLineKey != "" && variant.BusinessLineKey != businessLineKey {
			continue
		}
		if len(variant.RoleIDs) == 0 {
			if variant.BusinessLineKey != "" {
				return variant.FormID
			}
			continue
		}
		if memberID != "" && slices.ContainsFunc(variant.RoleIDs, func(roleID string) bool { return slices.Contains(assignments[roleID], memberID) }) {
			return variant.FormID
		}
	}
	return kind.DetailFormID
}

func readRecordDetailFormID(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind ProjectWorkItemType, memberID string, record Record) (string, error) {
	var routingKey string
	if record.BusinessLineID != "" && slices.ContainsFunc(kind.DetailFormVariants, func(variant ProjectDetailFormVariant) bool {
		return variant.BusinessLineKey != ""
	}) {
		var err error
		routingKey, err = readHistoricalRecordBusinessLineRoutingKey(ctx, tx, tenantID, projectID, record.ID)
		if err != nil {
			return "", err
		}
	}
	return selectedDetailFormID(kind, memberID, record.RoleAssignments, routingKey), nil
}

func definitionRecordForm(config ProjectDefinition, formID string) *ProjectForm {
	if formID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == formID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

func validateCreateFormFields(config ProjectDefinition, kind ProjectWorkItemType, values map[string]json.RawMessage) error {
	return validateCreateFormFieldsWithInputs(config, kind, values, nil)
}

func validateCreateFormFieldsWithInputs(config ProjectDefinition, kind ProjectWorkItemType, values map[string]json.RawMessage, runtimeInputs []string) error {
	form := definitionRecordForm(config, kind.CreateFormID)
	if form == nil {
		return nil
	}
	fields := projectTypeFields(config, kind)
	for _, field := range form.Fields {
		canBecomeRequired := field.RequiredWhen != nil && slices.Contains(runtimeInputs, field.RequiredWhen.FieldID)
		if (field.Required || canBecomeRequired || projectFormConditionMatches(field.RequiredWhen, values)) &&
			!slices.Contains(runtimeInputs, field.FieldID) && !recordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			return invalid("create_form_required_field", "请填写创建表单的必填字段")
		}
	}
	return nil
}

func validateCreateFormRoles(config ProjectDefinition, kind ProjectWorkItemType, assignments map[string][]string, inactiveRoleIDs ...string) error {
	form := definitionRecordForm(config, kind.CreateFormID)
	if form != nil {
		for _, roleID := range form.RequiredRoleIDs {
			if !slices.Contains(inactiveRoleIDs, roleID) && len(assignments[roleID]) == 0 {
				return invalid("create_form_required_role", "请为创建表单的必填角色分配人员")
			}
		}
	}
	return nil
}

func recordFormHasRequiredValue(field Field, value json.RawMessage) bool {
	field.Required = true
	return len(value) > 0 && validateRecordFieldValue(field, value) == nil
}

func validateDetailFormEdit(config ProjectDefinition, kind ProjectWorkItemType, formID string, record Record, submitted, values map[string]json.RawMessage) error {
	form := definitionRecordForm(config, formID)
	if form == nil || len(submitted) == 0 {
		return nil
	}
	changed := func(id string) bool {
		_, sent := submitted[id]
		return sent && !bytes.Equal(record.Values[id], values[id])
	}
	fields := projectTypeFields(config, kind)
	for _, field := range form.Fields {
		triggerChanged := field.RequiredWhen != nil && changed(field.RequiredWhen.FieldID)
		if (changed(field.FieldID) || triggerChanged) && (field.Required || projectFormConditionMatches(field.RequiredWhen, values)) &&
			!recordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			return invalid("detail_form_required_field", "请保留或补齐详情表单的必填字段")
		}
	}
	return nil
}

func validateTaskTemplateCreateForms(config ProjectDefinition, templates []TaskTemplate) error {
	types := indexBy(config.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	workflows := indexBy(config.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, template := range templates {
		parent := types[template.ParentTypeID]
		if _, err := validateTaskTemplateOwnerNodes(template, parent, workflows); err != nil {
			return err
		}
		if _, err := validateTaskTemplateNodeDependencies(template, parent, workflows); err != nil {
			return err
		}
		for _, entry := range template.Items {
			if err := validateTaskTemplateItemCreateForm(config, workflows, parent, template.ID, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTaskTemplateItemCreateForm(config ProjectDefinition, workflows map[string]ProjectWorkflow, parent ProjectWorkItemType, templateID string, entry TaskTemplateItem) error {
	kind, err := configuredProjectType(config, entry.TypeID)
	if err != nil {
		return err
	}
	if entry.AssigneeRoleID != "" && !slices.Contains(parent.RoleIDs, entry.AssigneeRoleID) {
		return invalidTaskTemplateAssigneeRole()
	}
	if entry.WorkflowID != "" {
		workflow := workflows[entry.WorkflowID]
		if workflow.ID == "" || !slices.Contains(kind.WorkflowIDs, workflow.ID) {
			return invalidTaskTemplateWorkflow()
		}
	}
	values, err := recordDefaultsWithInputs(entry.Values, config, kind, entry.InputFieldIDs)
	if err == nil {
		err = validateCreateFormFieldsWithInputs(config, kind, values, entry.InputFieldIDs)
	}
	if err != nil {
		return invalid("task_template_create_form_incompatible", fmt.Sprintf("任务模板 %s 的子任务 %s 不符合创建字段要求", templateID, entry.ID))
	}
	if generatedRecordNeedsBusinessLine(kind.BusinessLineForm, values, entry.InputFieldIDs) {
		return invalid("task_template_business_line_required", fmt.Sprintf("任务模板 %s 的子任务 %s 须配置业务线默认规则", templateID, entry.ID))
	}
	if taskTemplateRequiresCrossSpaceField(kind, entry, values) {
		return invalid("task_template_cross_space_field_required", fmt.Sprintf("任务模板 %s 的子任务 %s 有必填的跨空间关联字段，需要单独创建", templateID, entry.ID))
	}
	if len(entry.DependsOn) > 0 {
		workflowID := entry.WorkflowID
		if workflowID == "" {
			businessLineKey := generatedBusinessLineRoutingKey(kind)
			// Runtime inputs can change the selected flow, so the applied batch
			// validates the initial status of the resulting record as well.
			for _, rule := range kind.WorkflowSelectionRules {
				if (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition ProjectFormCondition) bool {
					return slices.Contains(entry.InputFieldIDs, condition.FieldID)
				}) {
					return nil
				}
			}
			workflowID = selectRecordCreationWorkflowForBusinessLine(kind, "", values, businessLineKey)
		}
		if workflowID != "" {
			workflow := workflows[workflowID]
			return validateTaskTemplateInitialStatus(entry, workflow.Statuses, workflow.InitialStatusID)
		}
	}
	return nil
}

func taskTemplateRequiresCrossSpaceField(kind ProjectWorkItemType, entry TaskTemplateItem, values map[string]json.RawMessage) bool {
	businessLineKey := generatedBusinessLineRoutingKey(kind)
	primary := selectRecordCreationWorkflowForBusinessLine(kind, entry.WorkflowID, values, businessLineKey)
	if hasRequiredCrossSpaceField(kind, primary) {
		return true
	}
	if entry.WorkflowID != "" {
		return false
	}
	if !slices.ContainsFunc(kind.WorkflowSelectionRules, func(rule WorkflowSelectionRule) bool {
		return (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition ProjectFormCondition) bool {
			return slices.Contains(entry.InputFieldIDs, condition.FieldID)
		})
	}) {
		return false
	}
	if hasRequiredCrossSpaceField(kind, kind.DefaultWorkflowID) {
		return true
	}
	return slices.ContainsFunc(kind.WorkflowSelectionRules, func(rule WorkflowSelectionRule) bool {
		return (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && hasRequiredCrossSpaceField(kind, rule.WorkflowID)
	})
}
