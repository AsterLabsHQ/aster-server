package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	crossSpaceFieldCreate           = "create"
	projectBusinessLineCreateHidden = "hidden"
	businessLineDefaultUnavailable  = "business_line_default_unavailable"
	businessLineDefaultAmbiguous    = "business_line_default_ambiguous"
	roleAppearanceManual            = "manual"
	roleAppearanceConditional       = "conditional"
	maxRecordPlanDescendants        = 500
	nodeAssigneeModeRoleScope       = "role_scope"
)

// CreateRecordForm projects the create form metadata, defaults, workflow rules,
// role default bindings, business-line choices, and cross-space field bindings.
func (s *Service) CreateRecordForm(ctx context.Context, actor workitembiz.Actor, projectID, typeID string) (workitembiz.RecordForm, error) {
	var form workitembiz.RecordForm
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.loadCreatableRecordType(ctx, typeID, false); err != nil {
			return err
		}
		form, err = projectRecordForm(ctx, access, workitembiz.Record{TypeID: typeID}, revision, true, canEdit)
		return err
	})
	return form, err
}

// RecordDetailForm projects the detail form, layout, editability, role appearance
// options, schedule plan root, and scoped revision for one visible work item.
func (s *Service) RecordDetailForm(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.RecordForm, error) {
	var form workitembiz.RecordForm
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		find := findFullRecordIncludingArchived
		if actor.IsApplication() {
			find = findFullRecord
		}
		record, err := find(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		canEdit = canEdit && record.ArchivedAt == nil && record.Termination == nil && record.Freeze == nil
		var action recordActionAccess
		if canEdit || actor.Kind() == authz.Member {
			action, err = access.loadRecordActionAccess(ctx, record.ID)
			if err != nil {
				return err
			}
		}
		if canEdit {
			canEdit, err = action.allows(ctx, access, record, action.policy.Update, false)
			if err != nil {
				return err
			}
		}
		form, err = projectRecordForm(ctx, access, record, revision, false, canEdit)
		if err != nil {
			return err
		}
		form.RecordRevision, err = access.workItemRevision(ctx, record.ID, recordReadLifecycle(actor.IsApplication()))
		if err != nil {
			return err
		}
		// Only human members can follow work items an item, or archive and delete it here.
		if actor.Kind() == authz.Member {
			followed, followerCount, err := loadRecordFollowSummary(ctx, tx, actor.TenantID(), projectID, record.ID, actor.MemberID())
			if err != nil {
				return err
			}
			form.Followed, form.FollowerCount = &followed, &followerCount
			form.LifecycleActions, err = action.lifecycleActions(ctx, access, record)
			if err != nil {
				return err
			}
			if canEdit {
				canChange, err := access.canChangeRecordType(ctx, revision, record, true)
				if err != nil {
					return err
				}
				if canChange {
					form.LifecycleActions = append(form.LifecycleActions, workitembiz.RecordCapabilityChangeType)
				}
			}
		}
		if canEdit {
			if !actor.IsApplication() {
				form.RoleAppearanceOptions, err = loadRecordRoleAppearanceOptions(ctx, access, record)
				if err != nil {
					return err
				}
			}
			form.SchedulePlanRootID, err = editableRecordSchedulePlanRoot(ctx, access, record.ID)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return form, err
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
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
	) SELECT id FROM owners WHERE owner_id IS NULL`, access.actor.TenantID(), access.projectID, recordID,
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
	root, err := findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, rootID)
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

func readFullRecordDetailFormID(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind configmodel.ProjectWorkItemType, memberID string, record workitembiz.Record) (string, error) {
	var routingKey string
	if record.BusinessLineID != "" && slices.ContainsFunc(kind.DetailFormVariants, func(variant configmodel.ProjectDetailFormVariant) bool {
		return variant.BusinessLineKey != ""
	}) {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(line.routing_key, '')
			FROM records r
			JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id) =
				(r.tenant_id, r.business_line_space_id, r.business_line_id)
			WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, record.ID).Scan(&routingKey); err != nil {
			return "", err
		}
	}
	return workitemmodel.SelectedDetailFormID(kind, memberID, record.RoleAssignments, routingKey), nil
}

func projectWorkflowRoleDefinitions(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) []configmodel.ProjectRoleDefinition {
	roles := indexBy(config.Roles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	definitions := make([]configmodel.ProjectRoleDefinition, 0, len(kind.RoleIDs))
	for _, id := range kind.RoleIDs {
		definitions = append(definitions, roles[id])
	}
	return definitions
}

func projectRecordForm(ctx context.Context, access recordAccess, record workitembiz.Record, revision int64, create, canEdit bool) (workitembiz.RecordForm, error) {
	result := workitembiz.RecordForm{
		TypeID: record.TypeID, ConfigRevision: revision,
		Context: "detail", Fields: []RecordFormField{}, RequiredRoleIDs: []string{}, ConditionValues: map[string]json.RawMessage{},
	}
	if create {
		result.Context = "create"
	}
	config, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return workitembiz.RecordForm{}, err
	}
	var fields map[string]configmodel.Field
	var order []configmodel.ProjectFormField
	var defaults map[string]json.RawMessage
	var createRoleDefinitions []configmodel.ProjectRoleDefinition
	var hasNodeAssigneeBindings bool
	var businessLineForm *configmodel.ProjectBusinessLineForm
	var detailLayout *configmodel.ProjectDetailLayout
	kind, err := configuredProjectType(config, record.TypeID)
	if err != nil {
		return workitembiz.RecordForm{}, err
	}
	if err := populateCrossSpaceRecordForm(ctx, access, &result, record, kind, create, canEdit); err != nil {
		return workitembiz.RecordForm{}, err
	}
	fields = projectTypeFields(config, kind)
	var formID string
	var roles []configmodel.ProjectRoleDefinition
	if create {
		businessLineForm = kind.BusinessLineForm
		result.DefaultWorkflowID = kind.DefaultWorkflowID
		result.WorkflowSelectionRules = kind.WorkflowSelectionRules
		if !access.actor.IsApplication() {
			result.RoleDefaultRules = kind.RoleDefaultRules
			result.RoleDefaultBusinessLineModes = kind.RoleDefaultBusinessLineModes
			result.RoleAppearancePolicies = kind.RoleAppearancePolicies
			if access.admin || len(kind.RoleDefaultRules)+len(kind.RoleAppearancePolicies) != 0 {
				createRoleDefinitions = projectWorkflowRoleDefinitions(config, kind)
			}
		}
		workflows := indexBy(config.Workflows, func(workflow configmodel.ProjectWorkflow) string { return workflow.ID })
		for _, id := range kind.WorkflowIDs {
			workflow := workflows[id]
			result.Workflows = append(result.Workflows, RecordFormWorkflow{ID: workflow.ID, Name: workflow.Name})
			if workflow.NodeFlow != nil && slices.ContainsFunc(workflow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
				return effectiveNodeAssigneeMode(node) == nodeAssigneeModeDirect && node.AssigneeDefaults != nil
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
		formID, err = readFullRecordDetailFormID(ctx, access.tx, access.actor.TenantID(), access.projectID, kind, access.memberID(), record)
		if err != nil {
			return workitembiz.RecordForm{}, err
		}
		roles = record.RoleDefinitions
	}
	if canEdit && access.admin && len(roles) > 0 {
		result.CanAssignRoles, result.RoleDefinitions = true, roles
	}
	if form := definitionRecordForm(config, formID); form != nil {
		result.ID, order = form.ID, form.Fields
		result.RequiredRoleIDs = append(result.RequiredRoleIDs, form.RequiredRoleIDs...)
		if !create {
			detailLayout = form.DetailLayout
		}
	} else {
		for _, binding := range kind.FieldBindings {
			order = append(order, configmodel.ProjectFormField{FieldID: binding.FieldID})
		}
	}
	readable, err := access.readableRecordFieldIDs(ctx, record)
	if err != nil {
		return workitembiz.RecordForm{}, err
	}
	conditionValues := record.Values
	if create {
		result.WorkflowSelectionRules = visibleWorkflowSelectionRules(result.WorkflowSelectionRules, readable)
		if err := populateCreateFormRoleDefaults(ctx, access, &result, createRoleDefinitions, defaults, readable); err != nil {
			return workitembiz.RecordForm{}, err
		}
		if hasNodeAssigneeBindings && result.RoleDefaultsRevision == nil {
			snapshot, err := access.loadRecordRoleDefaults(ctx)
			if err != nil {
				return workitembiz.RecordForm{}, err
			}
			result.RoleDefaultsRevision = &snapshot.revision
		}
		populateCreateFormRoleAppearance(&result, createRoleDefinitions, defaults, readable)
		if businessLineForm != nil {
			if err := populateBusinessLineCreateForm(ctx, access, &result, *businessLineForm, defaults, readable); err != nil {
				return workitembiz.RecordForm{}, err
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
				return workitembiz.RecordForm{}, err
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
			writable, err = access.allowsRecordField(ctx, record, fieldDefinitionAccess(field).write, false)
			if err != nil {
				return workitembiz.RecordForm{}, err
			}
		}
		projected := RecordFormField{Field: field, ReadOnly: !writable, DefaultValue: defaults[field.ID]}
		projectRecordFormConditions(&projected, configured, readable, conditionValues, result.ConditionValues)
		result.Fields = append(result.Fields, projected)
	}
	nameValues := make(map[string]string)
	result.DetailLayout = projectRecordDetailLayout(detailLayout, result.Fields, record.Title, func(id string) string {
		if !fieldReadableByID(readable, id) {
			return ""
		}
		value, exists := nameValues[id]
		if !exists {
			value = relatedViewNameFieldValue(fields[id], record.Values[id])
			nameValues[id] = value
		}
		return value
	})
	return result, nil
}

func projectRecordFormConditions(field *RecordFormField, configured configmodel.ProjectFormField, readable map[string]bool,
	values, projected map[string]json.RawMessage) {
	// The controlling field can be outside this form's layout.
	project := func(condition *configmodel.ProjectFormCondition) *configmodel.ProjectFormCondition {
		if condition == nil || !fieldReadableByID(readable, condition.FieldID) {
			return nil
		}
		if value := values[condition.FieldID]; len(value) != 0 {
			projected[condition.FieldID] = value
		}
		return condition
	}
	field.RequiredWhen = project(configured.RequiredWhen)
	field.VisibleWhen = project(configured.VisibleWhen)
	field.ReadOnlyWhen = project(configured.ReadOnlyWhen)
}

func projectRecordDetailLayout(layout *configmodel.ProjectDetailLayout, fields []RecordFormField, recordTitle string,
	nameFieldValue func(string) string) *RecordDetailLayout {
	if layout == nil {
		return nil
	}
	visibleFields := make(map[string]bool, len(fields))
	for _, field := range fields {
		visibleFields[field.ID] = true
	}
	result := &RecordDetailLayout{}
	for _, tab := range layout.Tabs {
		projectedTab := RecordDetailTab{
			ID: tab.ID, Name: tab.Name, Groups: []configmodel.ProjectDetailLayoutGroup{},
			RelatedViews: projectDetailRelatedViews(tab.RelatedViews, recordTitle, nameFieldValue),
		}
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

func projectDetailRelatedViews(views []configmodel.ProjectDetailRelatedView, recordTitle string, nameFieldValue func(string) string) []RecordDetailRelatedView {
	var result []RecordDetailRelatedView
	for _, view := range views {
		projected := RecordDetailRelatedView{
			ID:      view.ID,
			Name:    resolveRelatedViewName(view, recordTitle, nameFieldValue),
			Mode:    view.Mode,
			Sources: make([]RecordDetailRelatedViewSource, 0, len(view.Sources)),
			Columns: make([]RecordDetailRelatedViewColumn, 0, len(view.Columns)),
		}
		for _, source := range view.Sources {
			projected.Sources = append(projected.Sources, RecordDetailRelatedViewSource{
				ID: source.ID, Name: source.Name, RelationID: source.RelationID, Direction: source.Direction,
				CrossSpaceFieldID: source.CrossSpaceFieldID, ReadOnly: source.TypeID != "",
			})
		}
		for _, column := range view.Columns {
			if column.Kind == "field" || column.Kind == "aggregate" {
				continue
			}
			projected.Columns = append(projected.Columns, RecordDetailRelatedViewColumn{Kind: column.Kind})
		}
		result = append(result, projected)
	}
	return result
}

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (definitionmodel.BusinessLineDirectory, error) {
	result := definitionmodel.BusinessLineDirectory{Items: []definitionmodel.BusinessLine{}}
	err := tx.QueryRowContext(ctx, `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`,
		tenantID, spaceID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return definitionmodel.BusinessLineDirectory{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	definitions, err := scanRows(rows, err, func(row scanner) (definitionmodel.BusinessLineDefinition, error) {
		var item definitionmodel.BusinessLineDefinition
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	})
	if err != nil {
		return definitionmodel.BusinessLineDirectory{}, err
	}
	result.Items, err = definitionmodel.ProjectBusinessLineTree(definitions)
	return result, err
}

func defaultBusinessLine(items []definitionmodel.BusinessLine, key string) (definitionmodel.BusinessLine, string) {
	if key == "" {
		return definitionmodel.BusinessLine{}, ""
	}
	var match definitionmodel.BusinessLine
	for _, item := range items {
		if !item.EffectiveActive || item.RoutingKey != key {
			continue
		}
		if match.ID != "" {
			return definitionmodel.BusinessLine{}, businessLineDefaultAmbiguous
		}
		match = item
	}
	if match.ID == "" {
		return definitionmodel.BusinessLine{}, businessLineDefaultUnavailable
	}
	return match, ""
}

func businessLineAncestorRoutingKeys(items []definitionmodel.BusinessLine, line definitionmodel.BusinessLine) []string {
	byID := indexBy(items, func(item definitionmodel.BusinessLine) string { return item.ID })
	var keys []string
	for parentID := line.ParentID; parentID != "" && len(keys) < definitionmodel.MaxBusinessLineDepth; {
		parent := byID[parentID]
		keys = append(keys, parent.RoutingKey)
		parentID = parent.ParentID
	}
	seen := map[string]bool{"": true, line.RoutingKey: true}
	return slices.DeleteFunc(keys, func(ancestor string) bool {
		duplicate := seen[ancestor]
		seen[ancestor] = true
		return duplicate
	})
}

func populateBusinessLineCreateForm(ctx context.Context, access recordAccess, form *workitembiz.RecordForm, policy configmodel.ProjectBusinessLineForm,
	defaults map[string]json.RawMessage, readable map[string]bool) error {
	var spaceID string
	if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		access.actor.TenantID(), access.projectID).Scan(&spaceID); err != nil {
		return err
	}
	directory, err := readBusinessLineDirectory(ctx, access.tx, access.actor.TenantID(), spaceID)
	if err != nil {
		return err
	}
	result := &RecordBusinessLineCreateForm{
		CreateMode: policy.CreateMode, DirectoryRevision: directory.Revision, Options: []definitionmodel.BusinessLine{},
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
	if policy.CreateMode != projectBusinessLineCreateHidden {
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

func populateCreateFormRoleDefaults(ctx context.Context, access recordAccess, form *workitembiz.RecordForm, roles []configmodel.ProjectRoleDefinition,
	defaults map[string]json.RawMessage, readable map[string]bool) error {
	modes := form.RoleDefaultBusinessLineModes
	form.RoleDefaultBusinessLineModes = nil
	form.RoleDefaultRules = slices.DeleteFunc(slices.Clone(form.RoleDefaultRules), func(rule configmodel.RoleDefaultRule) bool {
		return slices.ContainsFunc(rule.Conditions, func(condition configmodel.ProjectFormCondition) bool {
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
				form.RoleDefaultBindings = append(form.RoleDefaultBindings, workitembiz.ProjectRoleDefaultBinding{Key: rule.BindingKey, MemberIDs: members})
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

func populateCreateFormRoleAppearance(form *workitembiz.RecordForm, roles []configmodel.ProjectRoleDefinition, defaults map[string]json.RawMessage, readable map[string]bool) {
	policies := form.RoleAppearancePolicies
	form.RoleAppearancePolicies = nil
	for roleID, policy := range policies {
		if policy.Mode == roleAppearanceConditional {
			policy.Groups = slices.DeleteFunc(slices.Clone(policy.Groups), func(group configmodel.RoleAppearanceGroup) bool {
				return slices.ContainsFunc(group.Conditions, func(condition configmodel.ProjectFormCondition) bool {
					return !fieldReadableByID(readable, condition.FieldID)
				})
			})
			if len(policy.Groups) == 0 {
				continue
			}
		}
		if form.RoleAppearancePolicies == nil {
			form.RoleAppearancePolicies = make(map[string]configmodel.RoleAppearancePolicy, len(policies))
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

func canOverrideRecordRoleAppearance(policy configmodel.RoleAppearancePolicy) bool {
	return policy.Mode == roleAppearanceManual || policy.AllowOverride
}

func loadRecordRoleAppearanceDefinition(ctx context.Context, access recordAccess, record workitembiz.Record) ([]configmodel.ProjectRoleDefinition, map[string]configmodel.RoleAppearancePolicy, error) {
	if len(record.RoleDefinitions)+len(record.InactiveRoleIDs()) == 0 {
		return nil, nil, nil
	}
	revision, flow, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
	if err != nil || flow == nil || len(flow.Roles) == 0 {
		return nil, nil, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return nil, nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, nil, err
	}
	return flow.Roles, kind.RoleAppearancePolicies, nil
}

func loadRecordRoleAppearanceOptions(ctx context.Context, access recordAccess, record workitembiz.Record) ([]RecordRoleAppearanceOption, error) {
	roles, policies, err := loadRecordRoleAppearanceDefinition(ctx, access, record)
	if err != nil || len(policies) == 0 {
		return nil, err
	}
	inactive := record.InactiveRoleIDs()
	var options []RecordRoleAppearanceOption
	for _, role := range roles {
		if canOverrideRecordRoleAppearance(policies[role.ID]) {
			options = append(options, RecordRoleAppearanceOption{
				RoleID: role.ID, Name: role.Name, Active: !slices.Contains(inactive, role.ID),
			})
		}
	}
	return options, nil
}

func loadVisibleTaskTemplates(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, revision int64) ([]configmodel.TaskTemplate, error) {
	items := []configmodel.TaskTemplate{}
	if revision == 0 {
		return items, nil
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(snapshot->'taskTemplates', 'null'::jsonb), '[]'::jsonb)
		FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`,
		actor.TenantID(), projectID, revision).Scan(&raw); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return items, nil
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return nil, err
	}
	if access.admin {
		return items, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM entity_types WHERE tenant_id = $1 AND project_id = $2
		AND (NOT $4::boolean OR visibility = 'project')
		AND (cardinality(read_group_ids) = 0 OR `+authzsql.ActivePermissionGroup(authzsql.Ref("entity_types.tenant_id"), authzsql.Ref("entity_types.project_id"), authzsql.Param(3), authzsql.UnqualifiedGroupIDsColumn())+`)`,
		actor.TenantID(), projectID, access.memberID(), actor.IsApplication())
	types, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	visible := indexBy(types, func(id string) string { return id })
	return slices.DeleteFunc(items, func(template configmodel.TaskTemplate) bool {
		return visible[template.ParentTypeID] == "" || slices.ContainsFunc(template.Items, func(item configmodel.TaskTemplateItem) bool {
			return visible[item.TypeID] == "" || (actor.IsApplication() && item.AssigneeRoleID != "")
		})
	}), nil
}

func loadCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
	result := crossspacemodel.ProjectCrossSpaceFieldBindings{
		Fields:  []crossspacemodel.ProjectCrossSpaceField{},
		Options: []crossspacemodel.ProjectCrossSpaceFieldBindingOption{},
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return crossspacemodel.ProjectCrossSpaceFieldBindings{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT type_id, field_id, relation_id, candidate_scope FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id COLLATE "C", field_id COLLATE "C"`, tenantID, projectID)
	bindings, err := scanRows(rows, err, func(row scanner) (crossspacemodel.ProjectCrossSpaceFieldBinding, error) {
		var binding crossspacemodel.ProjectCrossSpaceFieldBinding
		var scope []byte
		if err := row.Scan(&binding.TypeID, &binding.FieldID, &binding.RelationID, &scope); err != nil {
			return binding, err
		}
		if len(scope) != 0 {
			if err := json.Unmarshal(scope, &binding.CandidateScope); err != nil {
				return binding, err
			}
		}
		return binding, nil
	})
	result.Bindings = bindings
	return result, err
}

func crossSpaceLinkOptionsForAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, anchor crossSpaceLinkRecord, requireEditor bool) ([]crossspacemodel.CrossSpaceRelation, error) {
	const head = ` SELECT ` + crossSpaceRelationColumns + `
		FROM cross_space_relations relation
		WHERE tenant_id = $1 AND state = 'active'
		AND ((source_space_id,source_project_id,source_type_id) = ($3,$8,$4) OR (target_space_id,target_project_id,target_type_id) = ($3,$8,$4))
		AND (cardinality(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END) = 0
			OR $5 = ANY(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END))
		AND EXISTS (SELECT 1 FROM accessible_projects project
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id) = (relation.tenant_id, project.id)
			WHERE project.space_id = CASE WHEN relation.source_space_id = $3 THEN relation.target_space_id ELSE relation.source_space_id END
			AND project.id = CASE WHEN relation.source_space_id = $3 THEN relation.target_project_id ELSE relation.source_project_id END
			AND (NOT $7::boolean OR project.editor)
			AND kind.id = CASE WHEN relation.source_space_id = $3 THEN relation.target_type_id ELSE relation.source_type_id END
			AND ($6 = false OR kind.visibility = 'project')
			AND (project.admin OR cardinality(kind.read_group_ids) = 0 OR `
	const tail = `))
		ORDER BY id COLLATE "C"`
	var (
		rows *sql.Rows
		err  error
	)
	if actor.IsApplication() {
		rows, err = tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+head+
			authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Ref("''"), authzsql.GroupIDsColumn(authzsql.Table("kind")))+tail,
			actor.TenantID(), actor.InstallationID(), anchor.SpaceID, anchor.TypeID, anchor.flowKey, true, requireEditor, anchor.ProjectID)
	} else {
		rows, err = tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+head+
			authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")))+tail,
			actor.TenantID(), actor.MemberID(), anchor.SpaceID, anchor.TypeID, anchor.flowKey, false, requireEditor, anchor.ProjectID)
	}
	return scanRows(rows, err, func(row scanner) (crossspacemodel.CrossSpaceRelation, error) {
		return crossspacemodel.ScanRelation(row)
	})
}

func newCrossSpaceFieldAnchor(ctx context.Context, access recordAccess, typeID, workflowID string) (crossSpaceLinkRecord, error) {
	var anchor crossSpaceLinkRecord
	if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`,
		access.actor.TenantID(), access.projectID).Scan(&anchor.SpaceID); err != nil {
		return anchor, err
	}
	anchor.ProjectID, anchor.TypeID, anchor.flowKey = access.projectID, typeID, workflowID
	return anchor, nil
}

func populateCrossSpaceRecordForm(ctx context.Context, access recordAccess, result *workitembiz.RecordForm, record workitembiz.Record,
	kind configmodel.ProjectWorkItemType, create, canEdit bool) error {
	showsField := func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) bool {
		return (create && slices.Contains(field.Contexts, crossSpaceFieldCreate)) || (!create && field.Applies(crossSpaceFieldDetail, record.WorkflowID))
	}
	if !slices.ContainsFunc(kind.CrossSpaceFields, showsField) {
		return nil
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID(), access.projectID)
	if err != nil {
		return err
	}
	result.CrossSpaceFieldBindingsRevision = &snapshot.Revision
	bindings := crossspacemodel.FieldRelationIDs(snapshot.Bindings, kind.ID)
	canReadPeer := record.ArchivedAt == nil
	if canReadPeer && access.actor.IsApplication() {
		if err := appInstallationAccess(ctx, access.tx, access.actor, applicationScopeWorkItemsRead, false); err != nil {
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "insufficient_scope" {
				return err
			}
			canReadPeer = false
		}
	}
	var anchor crossSpaceLinkRecord
	if canReadPeer {
		if create {
			anchor, err = newCrossSpaceFieldAnchor(ctx, access, kind.ID, kind.DefaultWorkflowID)
		} else {
			anchor, err = loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
		}
		if err != nil {
			return err
		}
	}
	readOptions := make(map[string]map[string]crossspacemodel.CrossSpaceRelation)
	writeOptions := make(map[string]map[string]crossspacemodel.CrossSpaceRelation)
	for _, field := range kind.CrossSpaceFields {
		if !showsField(field) {
			continue
		}
		projected := RecordFormCrossSpaceField{
			ID: field.ID, Name: field.Name, Required: create && field.RequiredOnCreate,
			ReadOnly: true, WorkflowIDs: field.WorkflowIDs,
		}
		if relationID := bindings[field.ID]; canReadPeer && relationID != "" {
			if create {
				anchor.flowKey = kind.DefaultWorkflowID
				if len(field.WorkflowIDs) > 0 {
					anchor.flowKey = field.WorkflowIDs[0]
				}
			}
			if readOptions[anchor.flowKey] == nil {
				options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, create)
				if err != nil {
					return err
				}
				readOptions[anchor.flowKey] = indexBy(options, func(relation crossspacemodel.CrossSpaceRelation) string { return relation.ID })
			}
			if relation := readOptions[anchor.flowKey][relationID]; relation.ID != "" {
				projected.RelationID = relation.ID
				if create {
					projected.PathSourceFieldID = crossSpacePathSourceField(kind, snapshot.Bindings, bindings, field.ID)
				}
				projected.Max = relation.TargetMax
				if anchor.matches(relation.Source) {
					projected.Max = relation.SourceMax
				}
				if create && canEdit {
					projected.ReadOnly = false
				} else if canEdit {
					if writeOptions[anchor.flowKey] == nil {
						options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, true)
						if err != nil {
							return err
						}
						writeOptions[anchor.flowKey] = indexBy(options, func(relation crossspacemodel.CrossSpaceRelation) string { return relation.ID })
					}
					projected.ReadOnly = writeOptions[anchor.flowKey][relationID].ID == ""
				}
			}
		}
		result.CrossSpaceFields = append(result.CrossSpaceFields, projected)
	}
	return nil
}

func crossSpacePathSourceField(kind configmodel.ProjectWorkItemType, projectBindings []crossspacemodel.ProjectCrossSpaceFieldBinding, relationIDs map[string]string, fieldID string) string {
	for _, binding := range projectBindings {
		if binding.TypeID != kind.ID || binding.FieldID != fieldID || binding.CandidateScope == nil || binding.CandidateScope.SharedPath == nil {
			continue
		}
		for _, field := range kind.CrossSpaceFields {
			if field.ID != fieldID && slices.Contains(field.Contexts, crossSpaceFieldCreate) &&
				relationIDs[field.ID] == binding.CandidateScope.SharedPath.SourceRelationID {
				return field.ID
			}
		}
	}
	return ""
}
