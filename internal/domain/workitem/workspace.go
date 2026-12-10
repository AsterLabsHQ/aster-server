package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
)

// Workspace returns the project workspace bootstrap payload visible to actor.
func (s *Service) Workspace(ctx context.Context, actor Actor, projectID string) (Workspace, error) {
	var result Workspace
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		project, revision, role, err := projectRoleAccessWithProject(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		result = Workspace{Project: project, Role: role, ConfigRevision: revision}
		scope := []any{actor.TenantID(), projectID}
		result.Types, err = loadProjectTypes(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		if role != "admin" {
			groups, err := activePermissionGroupIDs(ctx, tx, actor, projectID, "")
			if err != nil {
				return err
			}
			result.Types = slices.DeleteFunc(result.Types, func(kind configmodel.Type) bool {
				return len(kind.ReadGroupIDs) != 0 && !matchesGroupIDs(groups, kind.ReadGroupIDs)
			})
			for i := range result.Types {
				result.Types[i].VisibilityRules = nil
				result.Types[i].Fields = redactUnscopedFieldMetadata(result.Types[i].Fields)
			}
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		result.Definition = projectRuntimeDefinition(&definition, result.Types)
		if role != "admin" {
			redactRestrictedDefinitionData(result.Definition)
		}
		result.Modules, err = visibleProjectModules(ctx, tx, actor, projectID, role == "admin")
		if err != nil {
			return err
		}
		availableTypes := indexBy(result.Types, func(kind configmodel.Type) string { return kind.ID })
		result.Modules = slices.DeleteFunc(result.Modules, func(module configmodel.Module) bool {
			kind := availableTypes[module.TypeID]
			return kind.ID == "" || kind.Disabled
		})
		relRows, err := tx.QueryContext(ctx, `SELECT `+relationColumns+
			` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, scope...)
		result.Relations, err = scanRows(relRows, err, scanRelation)
		if err != nil {
			return err
		}
		result.Relations = slices.DeleteFunc(result.Relations, func(relation configmodel.Relation) bool {
			return availableTypes[relation.SourceTypeID].ID == "" || availableTypes[relation.TargetTypeID].ID == ""
		})
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		recRows, err := tx.QueryContext(ctx, recordQuery+
			` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.archived_at IS NULL AND `+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+` ORDER BY r.created_at, r.id`,
			actor.TenantID(), projectID, actor.MemberID(), role == "admin")
		result.Records, err = scanRows(recRows, err, scanFullRecord)
		if err != nil {
			return err
		}
		if err := access.projectRecords(ctx, result.Records); err != nil {
			return err
		}
		recordIDs := make([]string, len(result.Records))
		for i := range result.Records {
			recordIDs[i] = result.Records[i].ID
		}
		revisions, err := access.loadWorkItemRevisions(ctx, recordIDs, authzsql.Active)
		if err != nil {
			return err
		}
		visible := make(map[string]*Record, len(result.Records))
		for i := range result.Records {
			record := &result.Records[i]
			record.WorkItemRevision = revisions[record.ID]
			record.ChildCount = new(int64)
			visible[record.ID] = record
		}
		memberRows, err := tx.QueryContext(ctx, `SELECT pm.member_id, COALESCE(tm.name, u.nickname, u.name)
			FROM project_members pm JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
			LEFT JOIN users u ON u.id = tm.user_id
			WHERE pm.tenant_id = $1 AND pm.project_id = $2 ORDER BY COALESCE(tm.name, u.nickname, u.name), pm.member_id`, scope...)
		result.Members, err = scanRows(memberRows, err, scanMember)
		if err != nil {
			return err
		}
		linkRows, err := tx.QueryContext(ctx, `SELECT l.relation_id, l.source_id, l.target_id
			FROM record_links l
			JOIN records a ON (a.tenant_id, a.project_id, a.id) = (l.tenant_id, l.project_id, l.source_id)
			JOIN records b ON (b.tenant_id, b.project_id, b.id) = (l.tenant_id, l.project_id, l.target_id)
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND a.archived_at IS NULL AND b.archived_at IS NULL
			AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector
				WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(b.tenant_id, b.project_id, b.type_id, definition.target_field_id)
				AND `+authzsql.FieldReadable(authzsql.Table("b"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))+`))
			ORDER BY l.relation_id, l.source_id, l.target_id`, actor.TenantID(), projectID, actor.MemberID(), role == "admin")
		result.Links, err = scanRows(linkRows, err, scanLink)
		if err != nil {
			return err
		}
		result.Links = slices.DeleteFunc(result.Links, func(link Link) bool {
			return visible[link.SourceID] == nil || visible[link.TargetID] == nil
		})
		relations := indexBy(result.Relations, func(relation configmodel.Relation) string { return relation.ID })
		for _, link := range result.Links {
			if relations[link.RelationID].Hierarchy {
				parent, child := visible[link.SourceID], visible[link.TargetID]
				(*parent.ChildCount)++
				child.Parent = &RecordHierarchyParent{ID: parent.ID, Title: parent.Title, RelationID: link.RelationID}
			}
		}
		return nil
	})
	return result, err
}

func compoundChildrenHaveHelp(children []configmodel.CompoundFieldChild) bool {
	return slices.ContainsFunc(children, func(child configmodel.CompoundFieldChild) bool {
		return child.HelpText != "" || len(child.HelpLinks) != 0
	})
}

func redactCompoundChildHelp(children []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
	if !compoundChildrenHaveHelp(children) {
		return children
	}
	children = slices.Clone(children)
	for i := range children {
		children[i].HelpText = ""
		children[i].HelpLinks = nil
	}
	return children
}

// Bulk configuration responses lack a record or form context for evaluating
// the caller's field roles. Scoped schema and form readers project this metadata.
func redactUnscopedFieldMetadata(fields []configmodel.Field) []configmodel.Field {
	if !slices.ContainsFunc(fields, func(field configmodel.Field) bool {
		return field.Formula != nil || field.HelpText != "" || len(field.HelpLinks) != 0 || compoundChildrenHaveHelp(field.Children)
	}) {
		return fields
	}
	fields = slices.Clone(fields)
	for i := range fields {
		fields[i].Formula = nil
		fields[i].HelpText = ""
		fields[i].HelpLinks = nil
		fields[i].Children = redactCompoundChildHelp(fields[i].Children)
	}
	return fields
}

func redactProjectNodeResources(config *configmodel.ProjectDefinition) {
	if len(config.NodeResources) == 0 {
		return
	}
	config.NodeResources = nil
	config.Workflows = slices.Clone(config.Workflows)
	for i := range config.Workflows {
		workflow := &config.Workflows[i]
		workflow.NodeFlow = withoutNodeResourceLinks(workflow.NodeFlow)
	}
}

func withoutNodeResourceLinks(flow *configmodel.ProjectNodeFlow) *configmodel.ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ResourceID != "" }) {
		return flow
	}
	result := *flow
	result.Nodes = slices.Clone(flow.Nodes)
	for i := range result.Nodes {
		result.Nodes[i].ResourceID = ""
	}
	return &result
}

func withoutPlanDeliverableGeneration(plan *configmodel.ProjectPlanDeliverables) *configmodel.ProjectPlanDeliverables {
	if plan == nil || len(plan.Generate) == 0 {
		return plan
	}
	if len(plan.FieldIDs) == 0 && len(plan.Relations) == 0 {
		return nil
	}
	projected := *plan
	projected.Generate = nil
	return &projected
}

func withoutNodeDeliverableGeneration(flow *configmodel.ProjectNodeFlow) *configmodel.ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.PlanDeliverables != nil && len(node.PlanDeliverables.Generate) > 0
	}) {
		return flow
	}
	projected := *flow
	projected.Nodes = slices.Clone(flow.Nodes)
	for i := range projected.Nodes {
		node := &projected.Nodes[i]
		node.PlanDeliverables = withoutPlanDeliverableGeneration(node.PlanDeliverables)
	}
	return &projected
}

func redactRestrictedDefinitionData(definition *configmodel.ProjectDefinition) {
	redactProjectNodeResources(definition)
	definition.TaskResources = nil
	definition.ReviewElements = nil
	definition.AggregateFields = nil
	definition.Workflows = slices.Clone(definition.Workflows)
	for i := range definition.Workflows {
		workflow := &definition.Workflows[i]
		workflow.NodeFlow = withoutNodeDeliverableGeneration(workflow.NodeFlow)
	}
	definition.Forms = slices.Clone(definition.Forms)
	for i := range definition.Forms {
		definition.Forms[i].DetailLayout = nil
	}
	definition.Fields = slices.Clone(definition.Fields)
	for i := range definition.Fields {
		definition.Fields[i].Formula = nil
		definition.Fields[i].HelpText = ""
		definition.Fields[i].HelpLinks = nil
		definition.Fields[i].Children = redactCompoundChildHelp(definition.Fields[i].Children)
	}
	definition.Types = slices.Clone(definition.Types)
	for i := range definition.Types {
		kind := &definition.Types[i]
		kind.VisibilityRules = nil
		kind.PlanDeliverables = withoutPlanDeliverableGeneration(kind.PlanDeliverables)
		if len(kind.ReadGroupIDs) != 0 {
			kind.WorkflowSelectionRules = nil
			kind.RoleDefaultRules = nil
			kind.RoleDefaultBusinessLineModes = nil
			kind.RoleAppearancePolicies = nil
			kind.CrossSpaceFields = nil
			kind.BusinessLineForm = nil
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			binding := &kind.FieldBindings[j]
			if len(kind.ReadGroupIDs) != 0 || binding.HasReadRestrictions() {
				binding.DefaultValue = nil
			}
		}
	}
}

func projectRuntimeDefinition(definition *configmodel.ProjectDefinition, types []configmodel.Type) *configmodel.ProjectDefinition {
	visibleTypes := indexBy(types, func(kind configmodel.Type) string { return kind.ID })
	var selectedTypes []configmodel.ProjectWorkItemType
	fields, roles, workflows, transitionForms := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, kind := range definition.Types {
		if _, ok := visibleTypes[kind.ID]; !ok {
			continue
		}
		selectedTypes = append(selectedTypes, kind)
		for _, binding := range kind.FieldBindings {
			fields[binding.FieldID] = true
		}
		for _, role := range kind.RoleIDs {
			roles[role] = true
		}
		for _, workflow := range kind.WorkflowIDs {
			workflows[workflow] = true
		}
	}
	projection := *definition
	config := &projection
	config.Types = sliceOrEmpty(selectedTypes)
	config.Fields = filterReleaseItems(config.Fields, func(field configmodel.ProjectField) bool { return fields[field.ID] })
	config.Roles = filterReleaseItems(config.Roles, func(role configmodel.ProjectRoleDefinition) bool { return roles[role.ID] })
	config.Workflows = filterReleaseItems(config.Workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflows[workflow.ID] })
	for _, workflow := range config.Workflows {
		for _, edge := range workflow.Transitions {
			transitionForms[edge.FormID] = true
		}
		if workflow.NodeFlow != nil {
			for _, node := range workflow.NodeFlow.Nodes {
				transitionForms[node.FormID] = true
			}
		}
	}
	config.Forms = filterReleaseItems(config.Forms, func(form configmodel.ProjectForm) bool {
		_, bound := visibleTypes[form.TypeID]
		return bound && (form.Context != "transition" || transitionForms[form.ID])
	})
	config.Relations = filterReleaseItems(config.Relations, func(relation configmodel.Relation) bool {
		return visibleTypes[relation.SourceTypeID].ID != "" && visibleTypes[relation.TargetTypeID].ID != ""
	})
	if len(config.HierarchyTrees) > 0 {
		visibleRelations := indexBy(config.Relations, func(relation configmodel.Relation) string { return relation.ID })
		config.HierarchyTrees = filterReleaseItems(config.HierarchyTrees, func(tree configmodel.ProjectHierarchyTree) bool {
			if visibleTypes[tree.RootTypeID].ID == "" {
				return false
			}
			return !slices.ContainsFunc(tree.Levels, func(level configmodel.ProjectHierarchyTreeLevel) bool {
				return visibleTypes[level.TypeID].ID == "" ||
					(level.RelationID != "" && !visibleRelations[level.RelationID].Hierarchy)
			})
		})
	}
	if len(config.Rollups) > 0 {
		typesByID := indexBy(config.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID })
		relationsByID := indexBy(config.Relations, func(relation configmodel.Relation) string { return relation.ID })
		config.Rollups = filterReleaseItems(config.Rollups, func(rollup configmodel.ProjectRollup) bool {
			_, err := rollupTerminalTypes(rollup, typesByID, relationsByID)
			return err == nil
		})
	}
	return &projection
}

func filterReleaseItems[T any](items []T, visible func(T) bool) []T {
	filtered := make([]T, 0, len(items))
	for _, item := range items {
		if visible(item) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func loadProjectModules(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]configmodel.Module, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, type_id, name, COALESCE(icon, ''), hidden, COALESCE(default_view_id, ''), to_jsonb(visible_group_ids) FROM module_defs
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY position, id`, tenantID, projectID)
	return scanRows(rows, err, func(row scanner) (configmodel.Module, error) {
		var module configmodel.Module
		var groups []byte
		if err := row.Scan(&module.ID, &module.TypeID, &module.Name, &module.Icon, &module.Hidden, &module.DefaultViewID, &groups); err != nil {
			return configmodel.Module{}, err
		}
		if err := json.Unmarshal(groups, &module.VisibleGroupIDs); err != nil {
			return configmodel.Module{}, err
		}
		if len(module.VisibleGroupIDs) == 0 {
			module.VisibleGroupIDs = nil
		}
		return module, nil
	})
}

func visibleProjectModules(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin bool) ([]configmodel.Module, error) {
	modules, err := loadProjectModules(ctx, tx, actor.TenantID(), projectID)
	if err != nil || admin {
		return modules, err
	}
	modules, err = filterModuleVisibility(ctx, tx, actor, projectID, modules)
	if err != nil {
		return nil, err
	}
	return filterRestrictedModuleDefaults(ctx, tx, actor, projectID, modules)
}

func filterModuleVisibility(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, modules []configmodel.Module) ([]configmodel.Module, error) {
	if !slices.ContainsFunc(modules, func(module configmodel.Module) bool { return len(module.VisibleGroupIDs) > 0 }) {
		return modules, nil
	}
	memberGroups, err := activePermissionGroupIDs(ctx, tx, actor, projectID, "")
	if err != nil {
		return nil, err
	}
	visible := make([]configmodel.Module, 0, len(modules))
	for _, module := range modules {
		if len(module.VisibleGroupIDs) == 0 || slices.ContainsFunc(module.VisibleGroupIDs, func(group string) bool {
			return slices.Contains(memberGroups, group)
		}) {
			visible = append(visible, module)
		}
	}
	return visible, nil
}

func filterRestrictedModuleDefaults(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, modules []configmodel.Module) ([]configmodel.Module, error) {
	var ids []string
	for _, module := range modules {
		if module.DefaultViewID != "" {
			ids = append(ids, module.DefaultViewID)
		}
	}
	if len(ids) == 0 {
		return modules, nil
	}
	groupGrant := authzsql.ActivePermissionGroup(authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"), authzsql.Param(4), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")))
	kindGrant := authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(4), authzsql.GroupIDsColumn(authzsql.Table("kind")))
	rows, err := tx.QueryContext(ctx, `SELECT project_views.id FROM project_views LEFT JOIN LATERAL (
		SELECT $4::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $4
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND `+groupGrant+`
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'
		WHERE (project_views.tenant_id,project_views.project_id)=($1,$2)
		AND project_views.id=ANY($3::text[])
		AND (project_views.deleted_at IS NOT NULL OR (project_views.access_mode='restricted'
		AND NOT (view_grant.member_id IS NOT NULL AND (false::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR `+kindGrant+`))))))`,
		actor.TenantID(), projectID, ids, actor.MemberID())
	unavailable, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(modules, func(module configmodel.Module) bool { return slices.Contains(unavailable, module.DefaultViewID) }), nil
}
