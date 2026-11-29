package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type RecordForm struct {
	ID                              string                           `json:"id,omitempty"`
	TypeID                          string                           `json:"typeId"`
	Context                         string                           `json:"context"`
	ConfigRevision                  int64                            `json:"configRevision"`
	RecordRevision                  int64                            `json:"recordRevision,omitempty"`
	SchedulePlanRootID              string                           `json:"schedulePlanRootId,omitempty"`
	Fields                          []RecordFormField                `json:"fields"`
	DetailLayout                    *SpaceDetailLayout               `json:"detailLayout,omitempty"`
	ConditionValues                 map[string]json.RawMessage       `json:"conditionValues,omitempty"`
	RequiredRoleIDs                 []string                         `json:"requiredRoleIds"`
	CanAssignRoles                  bool                             `json:"canAssignRoles"`
	RoleDefinitions                 []SpaceRole                      `json:"roleDefinitions,omitempty"`
	SpaceReleaseRevision            int64                            `json:"spaceReleaseRevision,omitempty"`
	DefinitionSource                *ProjectTemplateDefinitionSource `json:"definitionSource,omitempty"`
	Workflows                       []RecordFormWorkflow             `json:"workflows,omitempty"`
	DefaultWorkflowID               string                           `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules          []WorkflowSelectionRule          `json:"workflowSelectionRules,omitempty"`
	RoleDefaultRules                []RoleDefaultRule                `json:"roleDefaultRules,omitempty"`
	RoleDefaultBusinessLineModes    map[string]string                `json:"roleDefaultBusinessLineModes,omitempty"`
	RoleAppearancePolicies          map[string]RoleAppearancePolicy  `json:"roleAppearancePolicies,omitempty"`
	RoleAppearanceOptions           []RecordRoleAppearanceOption     `json:"roleAppearanceOptions,omitempty"`
	RoleDefaultBindings             []ProjectRoleDefaultBinding      `json:"roleDefaultBindings,omitempty"`
	RoleDefaultsRevision            *int64                           `json:"roleDefaultsRevision,omitempty"`
	BusinessLine                    *RecordBusinessLineCreateForm    `json:"businessLine,omitempty"`
	CrossSpaceFields                []RecordFormCrossSpaceField      `json:"crossSpaceFields,omitempty"`
	CrossSpaceFieldBindingsRevision *int64                           `json:"crossSpaceFieldBindingsRevision,omitempty"`
}

type RecordBusinessLineCreateForm struct {
	CreateMode                          string              `json:"createMode"`
	RequiredWhen                        *SpaceFormCondition `json:"requiredWhen,omitempty"`
	DirectoryRevision                   int64               `json:"directoryRevision"`
	DefaultBusinessLineID               string              `json:"defaultBusinessLineId,omitempty"`
	EffectiveDefaultRoutingKey          string              `json:"effectiveDefaultRoutingKey,omitempty"`
	EffectiveDefaultAncestorRoutingKeys []string            `json:"effectiveDefaultAncestorRoutingKeys,omitempty"`
	DefaultIssue                        string              `json:"defaultIssue,omitempty"`
	Options                             []BusinessLine      `json:"options"`
}

type RecordFormWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type RecordFormField struct {
	Field
	ReadOnly     bool                `json:"readOnly"`
	DefaultValue json.RawMessage     `json:"defaultValue,omitempty"`
	RequiredWhen *SpaceFormCondition `json:"requiredWhen,omitempty"`
}

func (s *Store) CreateRecordForm(ctx context.Context, actor Principal, projectID, typeID string) (RecordForm, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordForm{}, err
	}
	defer tx.Rollback()
	revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordForm{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordForm{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, typeID, false); err != nil {
		return RecordForm{}, err
	}
	form, err := projectRecordForm(ctx, access, Record{TypeID: typeID}, revision, true, canEdit)
	if err != nil {
		return RecordForm{}, err
	}
	return form, tx.Commit()
}

func (s *Store) RecordDetailForm(ctx context.Context, actor Principal, projectID, recordID string) (RecordForm, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordForm{}, err
	}
	defer tx.Rollback()
	revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordForm{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordForm{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordForm{}, err
	}
	find := findRecordIncludingArchived
	if actor.IsApplication() {
		find = findRecord
	}
	record, err := find(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordForm{}, err
	}
	canEdit = canEdit && record.ArchivedAt == nil
	if canEdit {
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return RecordForm{}, err
		}
		canEdit, err = action.allows(ctx, access, record, action.policy.Update, false)
		if err != nil {
			return RecordForm{}, err
		}
	}
	form, err := projectRecordForm(ctx, access, record, revision, false, canEdit)
	if err != nil {
		return RecordForm{}, err
	}
	if canEdit {
		if !actor.IsApplication() {
			form.RoleAppearanceOptions, err = loadRecordRoleAppearanceOptions(ctx, access, record)
			if err != nil {
				return RecordForm{}, err
			}
		}
		form.SchedulePlanRootID, err = editableRecordSchedulePlanRoot(ctx, access, record.ID)
		if err != nil {
			return RecordForm{}, err
		}
	}
	return form, tx.Commit()
}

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
			AND `+recordVisibilitySQL("r", "$4", "$5")+`
	) SELECT id FROM owners WHERE owner_id IS NULL`, access.actor.TenantID, access.projectID, recordID,
		access.memberID(), access.admin, maxRecordPlanDescendants+1).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return rootID, err
}

func editableRecordSchedulePlanRoot(ctx context.Context, access recordAccess, recordID string) (string, error) {
	rootID, err := visiblePlanTaskRoot(ctx, access, recordID)
	if err != nil || rootID == "" || rootID == recordID {
		return rootID, err
	}
	root, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, rootID)
	if err != nil {
		return "", err
	}
	action, err := access.loadRecordActionAccess(ctx, rootID)
	if err != nil {
		return "", err
	}
	allowed, err := action.allows(ctx, access, root, action.policy.Update, false)
	if err != nil || !allowed {
		return "", err
	}
	return rootID, nil
}

func authorizeRecordForm(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, create bool) (int64, bool, error) {
	if !actor.IsApplication() {
		_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
		if err == nil && create && role == "viewer" {
			err = &Error{Code: "project_read_only", Message: "当前成员没有项目写权限", Status: 403}
		}
		return revision, role != "viewer", err
	}
	scope := ApplicationScopeWorkItemsRead
	if create {
		scope = ApplicationScopeWorkItemsWrite
	}
	revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope, false)
	if err != nil {
		return 0, false, err
	}
	var canEdit bool
	if err := tx.QueryRowContext(ctx, `SELECT role = 'editor' FROM application_project_grants
		WHERE tenant_id = $1 AND project_id = $2 AND installation_id = $3`, actor.TenantID, projectID, actor.InstallationID).Scan(&canEdit); err != nil {
		return 0, false, err
	}
	if create && !canEdit {
		return 0, false, &Error{Code: "project_read_only", Message: "当前应用没有项目写权限", Status: 403}
	}
	if !create && canEdit {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsWrite, false); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "insufficient_scope" {
				return revision, false, nil
			}
			return 0, false, err
		}
	}
	return revision, canEdit, nil
}

func selectedDetailFormID(kind SpaceType, memberID string, assignments map[string][]string, businessLineKey string) string {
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

func readRecordDetailFormID(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind SpaceType, memberID string, record Record) (string, error) {
	var routingKey string
	if record.BusinessLineID != "" && slices.ContainsFunc(kind.DetailFormVariants, func(variant SpaceDetailFormVariant) bool {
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

func spaceRecordForm(config SpaceConfiguration, formID string) *SpaceForm {
	if formID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == formID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

func projectRecordForm(ctx context.Context, access recordAccess, record Record, revision int64, create, canEdit bool) (RecordForm, error) {
	result := RecordForm{TypeID: record.TypeID, ConfigRevision: revision, RecordRevision: record.Revision,
		Context: "detail", Fields: []RecordFormField{}, RequiredRoleIDs: []string{}, ConditionValues: map[string]json.RawMessage{}}
	if create {
		result.Context = "create"
	}
	release, err := loadAdoptedSpaceRelease(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return RecordForm{}, err
	}
	var fields map[string]Field
	var order []SpaceFormField
	var defaults map[string]json.RawMessage
	var createRoleDefinitions []SpaceRole
	var hasNodeAssigneeBindings bool
	var businessLineForm *SpaceBusinessLineForm
	var detailLayout *SpaceDetailLayout
	if release == nil {
		kinds, err := loadProjectTypes(ctx, access.tx, access.actor.TenantID, access.projectID)
		if err != nil {
			return RecordForm{}, err
		}
		kind := indexBy(kinds, func(kind Type) string { return kind.ID })[record.TypeID]
		if kind.ID == "" {
			return RecordForm{}, invalid("unknown_type", "请选择当前项目的工作项类型")
		}
		fields = indexBy(kind.Fields, func(field Field) string { return field.ID })
		for _, field := range kind.Fields {
			order = append(order, SpaceFormField{FieldID: field.ID})
		}
	} else {
		result.DefinitionSource = release.TemplateDefinitionSource
		config := release.Configuration
		kind, err := configuredSpaceType(config, record.TypeID)
		if err != nil {
			return RecordForm{}, err
		}
		if err := populateCrossSpaceRecordForm(ctx, access, &result, record, release, kind, create, canEdit); err != nil {
			return RecordForm{}, err
		}
		fields = spaceTypeFields(config, kind)
		var formID string
		var roles []SpaceRole
		if create {
			businessLineForm = kind.BusinessLineForm
			result.SpaceReleaseRevision = release.Revision
			result.DefaultWorkflowID = kind.DefaultWorkflowID
			result.WorkflowSelectionRules = kind.WorkflowSelectionRules
			if !access.actor.IsApplication() {
				result.RoleDefaultRules = kind.RoleDefaultRules
				result.RoleDefaultBusinessLineModes = kind.RoleDefaultBusinessLineModes
				result.RoleAppearancePolicies = kind.RoleAppearancePolicies
				if access.admin || len(kind.RoleDefaultRules)+len(kind.RoleAppearancePolicies) != 0 {
					createRoleDefinitions = spaceWorkflowRoleDefinitions(config, kind)
				}
			}
			workflows := indexBy(config.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
			for _, id := range kind.WorkflowIDs {
				workflow := workflows[id]
				result.Workflows = append(result.Workflows, RecordFormWorkflow{ID: workflow.ID, Name: workflow.Name})
				if workflow.NodeFlow != nil && slices.ContainsFunc(workflow.NodeFlow.Nodes, func(node SpaceWorkflowNode) bool {
					return effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect && node.AssigneeDefaults != nil
				}) {
					hasNodeAssigneeBindings = true
				}
			}
			formID = kind.CreateFormID
			defaults = make(map[string]json.RawMessage, len(kind.FieldBindings))
			for _, binding := range kind.FieldBindings {
				defaults[binding.FieldID] = binding.DefaultValue
			}
			roles = createRoleDefinitions
		} else {
			formID, err = readRecordDetailFormID(ctx, access.tx, access.actor.TenantID, access.projectID, kind, access.memberID(), record)
			if err != nil {
				return RecordForm{}, err
			}
			roles = record.RoleDefinitions
		}
		if canEdit && access.admin && len(roles) > 0 {
			result.CanAssignRoles, result.RoleDefinitions = true, roles
		}
		if form := spaceRecordForm(config, formID); form != nil {
			result.ID, order = form.ID, form.Fields
			result.RequiredRoleIDs = append(result.RequiredRoleIDs, form.RequiredRoleIDs...)
			if !create {
				detailLayout = form.DetailLayout
			}
		} else {
			for _, binding := range kind.FieldBindings {
				order = append(order, SpaceFormField{FieldID: binding.FieldID})
			}
		}
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return RecordForm{}, err
	}
	conditionValues := record.Values
	if create {
		result.WorkflowSelectionRules = visibleWorkflowSelectionRules(result.WorkflowSelectionRules, readable)
		if err := populateCreateFormRoleDefaults(ctx, access, &result, createRoleDefinitions, defaults, readable); err != nil {
			return RecordForm{}, err
		}
		if hasNodeAssigneeBindings && result.RoleDefaultsRevision == nil {
			snapshot, err := access.loadRecordRoleDefaults(ctx)
			if err != nil {
				return RecordForm{}, err
			}
			result.RoleDefaultsRevision = &snapshot.revision
		}
		populateCreateFormRoleAppearance(&result, createRoleDefinitions, defaults, readable)
		if businessLineForm != nil {
			if err := populateBusinessLineCreateForm(ctx, access, &result, *businessLineForm, defaults, readable); err != nil {
				return RecordForm{}, err
			}
		}
		conditionValues = defaults
		if len(defaults) != 0 {
			for _, rule := range result.WorkflowSelectionRules {
				for _, condition := range rule.Conditions {
					if value := defaults[condition.FieldID]; len(value) != 0 {
						result.ConditionValues[condition.FieldID] = value
					}
				}
			}
			templates, err := loadVisibleTaskTemplates(ctx, access.tx, access.actor, access.projectID, revision)
			if err != nil {
				return RecordForm{}, err
			}
			for _, template := range templates {
				if condition := template.CreateCondition; template.ParentTypeID == record.TypeID && condition != nil && fieldReadableByID(readable, condition.FieldID) {
					if value := defaults[condition.FieldID]; len(value) != 0 {
						result.ConditionValues[condition.FieldID] = value
					}
				}
			}
		}
	}
	canReadFormula := formulaReadability(fields, func(id string) bool { return fieldReadableByID(readable, id) })
	for _, configured := range order {
		field, exists := fields[configured.FieldID]
		if !exists || (readable != nil && !readable[field.ID]) {
			continue
		}
		if field.Kind == formulaFieldKind && (create || !canReadFormula(field.ID)) {
			continue
		}
		field.Required = field.Required || configured.Required
		writable := false
		if canEdit && field.Kind != formulaFieldKind {
			writable, err = access.allowsField(ctx, record, recordFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs}, false)
			if err != nil {
				return RecordForm{}, err
			}
		}
		projected := RecordFormField{Field: field, ReadOnly: !writable, DefaultValue: defaults[field.ID]}
		if condition := configured.RequiredWhen; condition != nil && (readable == nil || readable[condition.FieldID]) {
			projected.RequiredWhen = condition
			if value := conditionValues[condition.FieldID]; len(value) != 0 {
				result.ConditionValues[condition.FieldID] = value
			}
		}
		result.Fields = append(result.Fields, projected)
	}
	result.DetailLayout = projectRecordDetailLayout(detailLayout, result.Fields)
	return result, nil
}

func projectRecordDetailLayout(layout *SpaceDetailLayout, fields []RecordFormField) *SpaceDetailLayout {
	if layout == nil {
		return nil
	}
	visibleFields := make(map[string]bool, len(fields))
	for _, field := range fields {
		visibleFields[field.ID] = true
	}
	result := &SpaceDetailLayout{}
	for _, tab := range layout.Tabs {
		projectedTab := SpaceDetailTab{ID: tab.ID, Name: tab.Name, Groups: []SpaceDetailGroup{},
			RelatedViews: projectDetailRelatedViews(tab.RelatedViews)}
		for _, group := range tab.Groups {
			group.FieldIDs = filterReleaseItems(group.FieldIDs, func(id string) bool { return visibleFields[id] })
			if len(group.FieldIDs) != 0 {
				projectedTab.Groups = append(projectedTab.Groups, group)
			}
		}
		if len(projectedTab.Groups)+len(projectedTab.RelatedViews) != 0 {
			result.Tabs = append(result.Tabs, projectedTab)
		}
	}
	if len(result.Tabs) == 0 {
		return nil
	}
	return result
}

func populateBusinessLineCreateForm(ctx context.Context, access recordAccess, form *RecordForm, policy SpaceBusinessLineForm,
	defaults map[string]json.RawMessage, readable map[string]bool) error {
	var spaceID string
	if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		access.actor.TenantID, access.projectID).Scan(&spaceID); err != nil {
		return err
	}
	directory, err := readBusinessLineDirectory(ctx, access.tx, access.actor.TenantID, spaceID, false)
	if err != nil {
		return err
	}
	result := &RecordBusinessLineCreateForm{
		CreateMode: policy.CreateMode, DirectoryRevision: directory.Revision, Options: []BusinessLine{},
	}
	if condition := policy.RequiredWhen; condition != nil && fieldReadableByID(readable, condition.FieldID) {
		result.RequiredWhen = condition
		if value := defaults[condition.FieldID]; len(value) != 0 {
			form.ConditionValues[condition.FieldID] = value
		}
	}
	line, issue := defaultBusinessLine(directory.Items, policy.DefaultRoutingKey)
	result.DefaultIssue = issue
	result.EffectiveDefaultRoutingKey = line.RoutingKey
	if line.ID != "" && len(form.RoleDefaultBusinessLineModes) != 0 {
		result.EffectiveDefaultAncestorRoutingKeys = businessLineAncestorRoutingKeys(directory.Items, line)
	}
	if policy.CreateMode != spaceBusinessLineCreateHidden {
		result.DefaultBusinessLineID = line.ID
		for _, option := range directory.Items {
			if option.EffectiveActive {
				result.Options = append(result.Options, option)
			}
		}
	}
	form.BusinessLine = result
	return nil
}

func populateCreateFormRoleDefaults(ctx context.Context, access recordAccess, form *RecordForm, roles []SpaceRole,
	defaults map[string]json.RawMessage, readable map[string]bool) error {
	modes := form.RoleDefaultBusinessLineModes
	form.RoleDefaultBusinessLineModes = nil
	form.RoleDefaultRules = slices.DeleteFunc(slices.Clone(form.RoleDefaultRules), func(rule RoleDefaultRule) bool {
		return slices.ContainsFunc(rule.Conditions, func(condition SpaceFormCondition) bool {
			return !fieldReadableByID(readable, condition.FieldID)
		})
	})
	if len(form.RoleDefaultRules) == 0 {
		return nil
	}
	snapshot, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	form.RoleDefaultsRevision = &snapshot.revision
	keys := make(map[string]bool)
	roleIDs := make(map[string]bool)
	for _, rule := range form.RoleDefaultRules {
		roleIDs[rule.RoleID] = true
		if mode := modes[rule.RoleID]; mode != "" {
			if form.RoleDefaultBusinessLineModes == nil {
				form.RoleDefaultBusinessLineModes = make(map[string]string)
			}
			form.RoleDefaultBusinessLineModes[rule.RoleID] = mode
		}
		if !keys[rule.BindingKey] {
			keys[rule.BindingKey] = true
			if members := snapshot.bindings[rule.BindingKey]; len(members) != 0 {
				form.RoleDefaultBindings = append(form.RoleDefaultBindings, ProjectRoleDefaultBinding{Key: rule.BindingKey, MemberIDs: members})
			}
		}
		for _, condition := range rule.Conditions {
			if value := defaults[condition.FieldID]; len(value) != 0 {
				form.ConditionValues[condition.FieldID] = value
			}
		}
	}
	if !form.CanAssignRoles {
		for _, role := range roles {
			if roleIDs[role.ID] {
				form.RoleDefinitions = append(form.RoleDefinitions, role)
			}
		}
	}
	return nil
}

func populateCreateFormRoleAppearance(form *RecordForm, roles []SpaceRole, defaults map[string]json.RawMessage, readable map[string]bool) {
	policies := form.RoleAppearancePolicies
	form.RoleAppearancePolicies = nil
	for roleID, policy := range policies {
		if policy.Mode == roleAppearanceConditional {
			policy.Groups = slices.DeleteFunc(slices.Clone(policy.Groups), func(group RoleAppearanceGroup) bool {
				return slices.ContainsFunc(group.Conditions, func(condition SpaceFormCondition) bool {
					return !fieldReadableByID(readable, condition.FieldID)
				})
			})
			if len(policy.Groups) == 0 {
				continue
			}
		}
		if form.RoleAppearancePolicies == nil {
			form.RoleAppearancePolicies = make(map[string]RoleAppearancePolicy, len(policies))
		}
		form.RoleAppearancePolicies[roleID] = policy
		for _, group := range policy.Groups {
			for _, condition := range group.Conditions {
				if value := defaults[condition.FieldID]; len(value) != 0 {
					form.ConditionValues[condition.FieldID] = value
				}
			}
		}
	}
	if len(form.RoleAppearancePolicies) != 0 && !form.CanAssignRoles {
		form.RoleDefinitions = roles
	}
}

func validateCreateFormFields(config SpaceConfiguration, kind SpaceType, values map[string]json.RawMessage) error {
	return validateCreateFormFieldsWithInputs(config, kind, values, nil)
}

func validateCreateFormFieldsWithInputs(config SpaceConfiguration, kind SpaceType, values map[string]json.RawMessage, runtimeInputs []string) error {
	form := spaceRecordForm(config, kind.CreateFormID)
	if form == nil {
		return nil
	}
	fields := spaceTypeFields(config, kind)
	for _, field := range form.Fields {
		canBecomeRequired := field.RequiredWhen != nil && slices.Contains(runtimeInputs, field.RequiredWhen.FieldID)
		if (field.Required || canBecomeRequired || spaceFormConditionMatches(field.RequiredWhen, values)) &&
			!slices.Contains(runtimeInputs, field.FieldID) && !recordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			return invalid("create_form_required_field", "请填写创建表单的必填字段")
		}
	}
	return nil
}

func validateCreateFormRoles(config SpaceConfiguration, kind SpaceType, assignments map[string][]string, inactiveRoleIDs ...string) error {
	form := spaceRecordForm(config, kind.CreateFormID)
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

func validateDetailFormEdit(config SpaceConfiguration, kind SpaceType, formID string, record Record, submitted, values map[string]json.RawMessage) error {
	form := spaceRecordForm(config, formID)
	if form == nil || len(submitted) == 0 {
		return nil
	}
	changed := func(id string) bool {
		_, sent := submitted[id]
		return sent && !bytes.Equal(record.Values[id], values[id])
	}
	fields := spaceTypeFields(config, kind)
	for _, field := range form.Fields {
		triggerChanged := field.RequiredWhen != nil && changed(field.RequiredWhen.FieldID)
		if (changed(field.FieldID) || triggerChanged) && (field.Required || spaceFormConditionMatches(field.RequiredWhen, values)) &&
			!recordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			return invalid("detail_form_required_field", "请保留或补齐详情表单的必填字段")
		}
	}
	return nil
}

func validateTaskTemplateCreateForms(config SpaceConfiguration, templates []TaskTemplate) error {
	types := indexBy(config.Types, func(kind SpaceType) string { return kind.ID })
	workflows := indexBy(config.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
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

func validateTaskTemplateItemCreateForm(config SpaceConfiguration, workflows map[string]SpaceWorkflow, parent SpaceType, templateID string, entry TaskTemplateItem) error {
	kind, err := configuredSpaceType(config, entry.TypeID)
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
				if (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition SpaceFormCondition) bool {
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

func taskTemplateRequiresCrossSpaceField(kind SpaceType, entry TaskTemplateItem, values map[string]json.RawMessage) bool {
	businessLineKey := generatedBusinessLineRoutingKey(kind)
	primary := selectRecordCreationWorkflowForBusinessLine(kind, entry.WorkflowID, values, businessLineKey)
	if hasRequiredCrossSpaceField(kind, primary) {
		return true
	}
	if entry.WorkflowID != "" {
		return false
	}
	if !slices.ContainsFunc(kind.WorkflowSelectionRules, func(rule WorkflowSelectionRule) bool {
		return (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition SpaceFormCondition) bool {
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
