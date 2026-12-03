package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

type TemplateConfigurationSummary struct {
	WorkItemTypes       int `json:"workItemTypes"`
	Fields              int `json:"fields"`
	AggregateFields     int `json:"aggregateFields,omitempty"`
	Relationships       int `json:"relationships"`
	Rollups             int `json:"rollups,omitempty"`
	Workflows           int `json:"workflows"`
	NodeResources       int `json:"nodeResources,omitempty"`
	TaskResources       int `json:"taskResources,omitempty"`
	ReviewElements      int `json:"reviewElements,omitempty"`
	Forms               int `json:"forms"`
	Roles               int `json:"roles"`
	Modules             int `json:"modules"`
	TaskTemplates       int `json:"taskTemplates"`
	SharedViews         int `json:"sharedViews"`
	AutomationTemplates int `json:"automationTemplates,omitempty"`
}

type ProjectCreationPreview struct {
	SpaceID          string                       `json:"spaceId,omitempty"`
	TemplateID       string                       `json:"templateId,omitempty"`
	TemplateRevision int64                        `json:"templateRevision,omitempty"`
	TemplateParts    *[]string                    `json:"templateParts,omitempty"`
	Summary          TemplateConfigurationSummary `json:"summary"`
	Dependencies     ProjectCreationDependencies  `json:"dependencies"`
	Issues           []ConfigurationIssue         `json:"issues"`
	CanCreate        bool                         `json:"canCreate"`
	PreviewHash      string                       `json:"previewHash,omitempty"`
}

type ProjectCreationDependencies struct {
	PermissionGroups          []TenantPermissionGroupSummary      `json:"permissionGroups"`
	PermissionGroupBindings   []ProjectCreationGroupBinding       `json:"permissionGroupBindings,omitempty"`
	Roles                     []ProjectRoleDefinition             `json:"roles"`
	RoleDefaultBindingKeys    []string                            `json:"roleDefaultBindingKeys,omitempty"`
	BusinessLineRouting       *ProjectCreationBusinessLineRouting `json:"businessLineRouting,omitempty"`
	CrossSpaceFields          []ProjectCrossSpaceField            `json:"crossSpaceFields,omitempty"`
	CrossProjectDateRuleSlots []ProjectCrossProjectDateRuleSlot   `json:"crossProjectDateRuleSlots,omitempty"`
}

type ProjectCreationBusinessLineRouting struct {
	DirectoryRevision int64                           `json:"directoryRevision"`
	Bindings          []ProjectCreationRoutingBinding `json:"bindings"`
}

type ProjectCreationRoutingBinding struct {
	Key             string   `json:"key"`
	BusinessLineIDs []string `json:"businessLineIds"`
}

type ProjectCreationGroupBinding struct {
	SourceGroupID   string `json:"sourceGroupId"`
	SourceName      string `json:"sourceName"`
	SourceActive    bool   `json:"sourceActive"`
	SourceAvailable bool   `json:"sourceAvailable"`
	TargetGroupID   string `json:"targetGroupId"`
	TargetName      string `json:"targetName"`
	TargetActive    bool   `json:"targetActive"`
	TargetAvailable bool   `json:"targetAvailable"`
}

// projectCreationPlan is the content a new project copies from its template: its own copy of
// the template's definition, after any permission group mappings, and the selected parts.
type projectCreationPlan struct {
	config           ProjectConfig
	definition       *ProjectDefinition
	sharedViews      []templateViewSnapshot
	templateRevision int64
	sourceGroupIDs   []string
}

const maxProjectCreationGroupMappings = 128

func normalizeProjectCreation(input *CreateProjectInput) error {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return invalid("invalid_project", "项目名称须为 1 至 120 字")
	}
	// A project is created inside a space and belongs to it.
	input.SpaceID = strings.TrimSpace(input.SpaceID)
	if input.SpaceID == "" {
		return invalid("project_space_required", "请在空间内创建项目")
	}
	if err := normalizeProjectTemplateParts(input); err != nil {
		return err
	}
	if input.TemplateRevision < 0 || (input.TemplateRevision > 0 && input.TemplateID == "") {
		return invalid("invalid_template_revision", "指定模板版本时请选择项目模板和有效的版本号")
	}
	if input.TemplateRevision > 0 {
		if _, builtin := findBuiltinProjectTemplate(input.TemplateID); builtin {
			if input.TemplateRevision != 1 {
				return invalid("invalid_template_revision", "内置模板仅支持版本 1")
			}
			// Explicit v1 and the implicit built-in selection have identical behavior.
			input.TemplateRevision = 0
		}
	}
	if input.TemplateID == "" {
		input.TemplateID = "blank"
	}
	if input.IncludeSampleData && !projectTemplateOffersSamples(input.TemplateID) {
		return invalid("sample_data_unavailable", "只有软件研发或内容制作内置模板可以加入示例数据")
	}
	if len(input.GroupMappings) > maxProjectCreationGroupMappings {
		return invalid("invalid_project_creation_group_mapping", "建项最多可以指定 128 条权限组映射")
	}
	for source, target := range input.GroupMappings {
		if !configIdentifier.MatchString(source) || !configIdentifier.MatchString(target) {
			return invalid("invalid_project_creation_group_mapping", "权限组映射须使用有效的来源和目标权限组标识")
		}
	}
	bindings, err := normalizeProjectCrossProjectDateRuleBindings("", input.CrossProjectDateRuleBindings)
	if err != nil {
		return err
	}
	input.CrossProjectDateRuleBindings = bindings
	if input.IdempotencyKey != "" && !configIdentifier.MatchString(input.IdempotencyKey) {
		return invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
	}
	if input.PreviewHash != "" {
		digest, err := hex.DecodeString(input.PreviewHash)
		if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != input.PreviewHash {
			return invalid("invalid_project_creation_preview", "请提供有效的项目建项预检摘要")
		}
	}
	return nil
}

func prepareProjectCreation(ctx context.Context, tx *sql.Tx, actor Principal, input CreateProjectInput, write bool) (projectCreationPlan, error) {
	space, err := spaceAccess(ctx, tx, actor, input.SpaceID, write)
	if err != nil {
		return projectCreationPlan{}, err
	}
	source, err := loadProjectTemplate(ctx, tx, actor, input)
	if err != nil {
		return projectCreationPlan{}, err
	}
	if source.revision > 0 && space.Role != "admin" {
		if err := authorizeProjectTemplateUse(ctx, tx, actor, input, source.contents, write); err != nil {
			return projectCreationPlan{}, err
		}
	}
	plan := projectCreationPlan{config: source.contents.config, definition: &source.contents.definition, templateRevision: source.revision}
	plan.sharedViews = selectProjectTemplateParts(&plan.config, source.contents.views, input.TemplateParts)
	plan.sourceGroupIDs = projectCreationGroupIDs(plan.config)
	if len(input.GroupMappings) != 0 {
		for source := range input.GroupMappings {
			if _, used := slices.BinarySearch(plan.sourceGroupIDs, source); !used {
				return projectCreationPlan{}, invalid("invalid_project_creation_group_mapping", "权限组映射须使用实际带入的来源权限组")
			}
		}
		remapProjectDefinitionGroups(plan.definition, input.GroupMappings)
		remapTemplateModuleGroups(plan.config.Modules, input.GroupMappings)
		plan.config.Types = materializeProjectDefinition(*plan.definition).Types
	}
	if includesProjectTemplatePart(input.TemplateParts, templatePartTaskTemplates) {
		if err := validateTaskTemplateCreateForms(*plan.definition, plan.config.TaskTemplates); err != nil {
			return projectCreationPlan{}, err
		}
	}
	config, err := normalizeConfigWithCatalog(plan.config, plan.definition)
	if err != nil {
		return projectCreationPlan{}, err
	}
	if err := validateAutomationTemplates(config.AutomationTemplates, config.Types, plan.definition); err != nil {
		return projectCreationPlan{}, err
	}
	catalog := viewCatalog{definition: plan.definition, types: indexBy(config.Types, func(kind Type) string { return kind.ID }),
		workflowStatuses: viewWorkflowStatuses(plan.definition)}
	for _, view := range plan.sharedViews {
		validate := catalog.validateCriteriaAudience
		if view.Mode == projectViewModeTree {
			validate = catalog.validate
		}
		if err := validate(view.ViewInput); err != nil {
			return projectCreationPlan{}, err
		}
	}
	config.Revision = 1
	plan.config = config
	return plan, nil
}

// The creator becomes a project administrator who can read everything copied
// into the project. A space member can instantiate only content their template
// release projection already allows them to see.
func authorizeProjectTemplateUse(ctx context.Context, tx *sql.Tx, actor Principal, input CreateProjectInput, contents projectTemplateContents, write bool) error {
	if write {
		groupIDs := projectCreationGroupIDs(contents.config)
		groupIDs = slices.AppendSeq(groupIDs, maps.Values(input.GroupMappings))
		if len(groupIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `SELECT id FROM tenant_permission_groups
				WHERE tenant_id = $1 AND id = ANY($2::text[]) AND (space_id IS NULL OR space_id = $3)
				ORDER BY id FOR SHARE`, actor.TenantID, groupIDs, input.SpaceID); err != nil {
				return err
			}
		}
	}
	fullConfig, fullDefinition, fullViews := contents.preview(true)
	config, definition, views := contents.preview(false)
	visible := ProjectTemplateRelease{Configuration: config, Definition: definition, SharedViews: views}
	if err := visible.filterMemberVisibility(ctx, tx, actor, input.SpaceID); err != nil {
		return err
	}
	// Selecting sections may clear module references to omitted views.
	fullConfig.Modules = slices.Clone(fullConfig.Modules)
	visible.Configuration.Modules = slices.Clone(visible.Configuration.Modules)
	fullViews = selectProjectTemplateParts(&fullConfig, fullViews, input.TemplateParts)
	visible.SharedViews = selectProjectTemplateParts(&visible.Configuration, visible.SharedViews, input.TemplateParts)
	if !sameDefinition(fullConfig, visible.Configuration) || !sameDefinition(fullDefinition, visible.Definition) ||
		!sameDefinition(fullViews, visible.SharedViews) {
		return &Error{Code: "project_template_full_use_forbidden", Message: "需要空间管理员权限才能复制此模板包含的受限配置", Status: 403}
	}
	return nil
}

func (s *Store) PreviewProjectCreation(ctx context.Context, actor Principal, input CreateProjectInput) (ProjectCreationPreview, error) {
	if err := normalizeProjectCreation(&input); err != nil {
		return ProjectCreationPreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectCreationPreview{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return ProjectCreationPreview{}, err
	}
	plan, err := prepareProjectCreation(ctx, tx, actor, input, false)
	if err != nil {
		return ProjectCreationPreview{}, err
	}
	preview, err := plan.preview(ctx, tx, actor, input, false)
	if err != nil {
		return ProjectCreationPreview{}, err
	}
	return preview, tx.Commit()
}

func (plan projectCreationPlan) preview(ctx context.Context, tx *sql.Tx, actor Principal, input CreateProjectInput, write bool) (ProjectCreationPreview, error) {
	groups, err := plan.previewGroups(ctx, tx, actor.TenantID, input.SpaceID, input.GroupMappings, write)
	if err != nil {
		return ProjectCreationPreview{}, err
	}
	preview := ProjectCreationPreview{SpaceID: input.SpaceID, Summary: summarizeTemplateConfiguration(plan.config, plan.definition, len(plan.sharedViews)),
		Dependencies: ProjectCreationDependencies{PermissionGroups: groups.targets, PermissionGroupBindings: groups.bindings, Roles: []ProjectRoleDefinition{}},
		Issues:       groups.issues, CanCreate: !groups.blocked}
	if input.TemplateID != "" && input.TemplateID != "blank" {
		preview.TemplateID = input.TemplateID
		preview.TemplateRevision = max(plan.templateRevision, 1)
		parts := []string{templatePartAutomationTemplates, templatePartModules, templatePartSharedViews, templatePartTaskTemplates}
		if input.TemplateParts != nil {
			parts = *input.TemplateParts
		}
		preview.TemplateParts = &parts
	}
	if plan.definition != nil {
		preview.Dependencies.Roles = sliceOrEmpty(plan.definition.Roles)
		preview.Dependencies.RoleDefaultBindingKeys = slices.Sorted(maps.Keys(projectRoleDefaultKeyLimits(plan.definition)))
		preview.Dependencies.CrossSpaceFields = projectCrossSpaceFields(plan.definition)
		routing, ambiguousDefault, err := previewProjectBusinessLineRouting(ctx, tx, actor.TenantID, input.SpaceID, *plan.definition)
		if err != nil {
			return ProjectCreationPreview{}, err
		}
		preview.Dependencies.BusinessLineRouting = routing
		if routing != nil && slices.ContainsFunc(routing.Bindings, func(binding ProjectCreationRoutingBinding) bool {
			return len(binding.BusinessLineIDs) == 0
		}) {
			preview.Issues = append(preview.Issues, ConfigurationIssue{Code: "project_creation_business_line_routing_unmapped",
				Message: "部分业务线规则尚无启用的业务线绑定。请在目标空间业务线目录中配置对应的路由键"})
		}
		if ambiguousDefault {
			preview.Issues = append(preview.Issues, ConfigurationIssue{Code: "project_creation_business_line_default_ambiguous",
				Message: "部分默认路由键对应多条启用业务线。请为默认值保留唯一匹配的业务线"})
		}
	}
	preview.Dependencies.CrossProjectDateRuleSlots = projectCrossProjectDateRuleSlots(plan.definition)
	if err := validateProjectCrossProjectDateRuleBindingSlots(input.CrossProjectDateRuleBindings, preview.Dependencies.CrossProjectDateRuleSlots); err != nil {
		return ProjectCreationPreview{}, err
	}
	bindingVersions, err := projectCrossProjectDateRuleBindingVersions(ctx, tx, actor, input.CrossProjectDateRuleBindings, write)
	if isProjectCrossProjectDateRuleBindingUnavailable(err) {
		issue := projectCrossProjectDateRuleBindingUnavailable()
		preview.Issues = append(preview.Issues, ConfigurationIssue{Code: issue.Code, Message: issue.Message})
		preview.CanCreate = false
	} else if err != nil {
		return ProjectCreationPreview{}, err
	}
	if len(plan.config.AutomationTemplates) != 0 {
		preview.Issues = append(preview.Issues, ConfigurationIssue{Code: "project_creation_automation_binding_pending",
			Message: "导入的自动化规则需在项目中绑定有权限的应用，完成绑定后才能运行"})
	}
	if input.IncludeSampleData {
		issues := projectTemplateSampleTypeIssues(input.TemplateID, plan.config.Types)
		preview.Issues = append(preview.Issues, issues...)
		preview.CanCreate = preview.CanCreate && len(issues) == 0
	}
	preview.Issues = append(preview.Issues, groups.advisories...)
	if !preview.CanCreate {
		return preview, nil
	}
	// Bind confirmation to the authorized plan, including the actual release selected by an implicit latest request.
	// Using the resolved revision lets clients explicitly pin that release in the final command.
	input.TemplateRevision = plan.templateRevision
	input.PreviewHash = ""
	encoded, err := json.Marshal(struct {
		Tenant                  string
		Member                  string
		Input                   CreateProjectInput
		Preview                 ProjectCreationPreview
		Configuration           ProjectConfig
		Definition              *ProjectDefinition
		SharedViews             []templateViewSnapshot
		DateRuleBindingVersions []projectDateRuleBindingVersion `json:",omitempty"`
	}{actor.TenantID, actor.MemberID, input, preview, plan.config, plan.definition, plan.sharedViews, bindingVersions})
	if err != nil {
		return ProjectCreationPreview{}, err
	}
	digest := sha256.Sum256(encoded)
	preview.PreviewHash = hex.EncodeToString(digest[:])
	return preview, nil
}

func previewProjectBusinessLineRouting(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config ProjectDefinition) (*ProjectCreationBusinessLineRouting, bool, error) {
	linesByKey := make(map[string][]string)
	defaultKeys := make(map[string]bool)
	for _, kind := range config.Types {
		if policy := kind.BusinessLineForm; policy != nil && policy.DefaultRoutingKey != "" {
			linesByKey[policy.DefaultRoutingKey] = []string{}
			defaultKeys[policy.DefaultRoutingKey] = true
		}
		for _, rule := range kind.WorkflowSelectionRules {
			if rule.BusinessLineKey != "" {
				linesByKey[rule.BusinessLineKey] = []string{}
			}
		}
		for _, rule := range kind.RoleDefaultRules {
			if rule.BusinessLineKey != "" {
				linesByKey[rule.BusinessLineKey] = []string{}
			}
		}
		for _, policy := range kind.RoleAppearancePolicies {
			for _, group := range policy.Groups {
				if group.BusinessLineKey != "" {
					linesByKey[group.BusinessLineKey] = []string{}
				}
			}
		}
		for _, variant := range kind.DetailFormVariants {
			if variant.BusinessLineKey != "" {
				linesByKey[variant.BusinessLineKey] = []string{}
			}
		}
	}
	for _, workflow := range config.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.AssigneeDefaults == nil {
				continue
			}
			for _, rule := range node.AssigneeDefaults.Rules {
				if rule.BusinessLineKey != "" {
					linesByKey[rule.BusinessLineKey] = []string{}
				}
			}
		}
	}
	if len(linesByKey) == 0 {
		return nil, false, nil
	}
	directory, err := readBusinessLineDirectory(ctx, tx, tenantID, spaceID, false)
	if err != nil {
		return nil, false, err
	}
	for _, line := range directory.Items {
		if ids, used := linesByKey[line.RoutingKey]; used && line.EffectiveActive {
			linesByKey[line.RoutingKey] = append(ids, line.ID)
		}
	}
	result := &ProjectCreationBusinessLineRouting{DirectoryRevision: directory.Revision, Bindings: make([]ProjectCreationRoutingBinding, 0, len(linesByKey))}
	ambiguousDefault := false
	for _, key := range slices.Sorted(maps.Keys(linesByKey)) {
		ids := linesByKey[key]
		slices.Sort(ids)
		result.Bindings = append(result.Bindings, ProjectCreationRoutingBinding{Key: key, BusinessLineIDs: ids})
		ambiguousDefault = ambiguousDefault || (defaultKeys[key] && len(ids) > 1)
	}
	return result, ambiguousDefault, nil
}

func summarizeTemplateConfiguration(config ProjectConfig, definition *ProjectDefinition, sharedViews int) TemplateConfigurationSummary {
	summary := TemplateConfigurationSummary{WorkItemTypes: len(config.Types), Relationships: len(config.Relations),
		Modules: len(config.Modules), TaskTemplates: len(config.TaskTemplates), SharedViews: sharedViews,
		AutomationTemplates: len(config.AutomationTemplates)}
	if definition != nil {
		summary.WorkItemTypes, summary.Relationships = len(definition.Types), len(definition.Relations)
		summary.Rollups = len(definition.Rollups)
		summary.AggregateFields = len(definition.AggregateFields)
		summary.Fields, summary.Workflows = len(definition.Fields), len(definition.Workflows)
		summary.NodeResources, summary.TaskResources = len(definition.NodeResources), len(definition.TaskResources)
		summary.ReviewElements = len(definition.ReviewElements)
		summary.Forms, summary.Roles = len(definition.Forms), len(definition.Roles)
		return summary
	}
	for _, kind := range config.Types {
		summary.Fields += len(kind.Fields)
		if kind.Workflow != nil {
			summary.Workflows++
		}
	}
	return summary
}

func projectCreationGroupIDs(config ProjectConfig) []string {
	references := moduleVisibilityGroupIDs(config.Modules)
	for _, kind := range config.Types {
		references = append(references, kind.ReadGroupIDs...)
		for _, rule := range kind.VisibilityRules {
			references = append(references, rule.GroupIDs...)
		}
		for _, field := range kind.Fields {
			references = append(references, field.ReadGroupIDs...)
			references = append(references, field.WriteGroupIDs...)
		}
		if kind.ActionPolicy != nil {
			for _, rule := range kind.ActionPolicy.rules() {
				if rule != nil {
					references = append(references, rule.GroupIDs...)
				}
			}
		}
	}
	slices.Sort(references)
	return slices.Compact(references)
}

type projectCreationGroupPreview struct {
	targets    []TenantPermissionGroupSummary
	bindings   []ProjectCreationGroupBinding
	issues     []ConfigurationIssue
	advisories []ConfigurationIssue
	blocked    bool
}

func (plan projectCreationPlan) previewGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, mappings map[string]string, write bool) (projectCreationGroupPreview, error) {
	result := projectCreationGroupPreview{targets: []TenantPermissionGroupSummary{}, issues: []ConfigurationIssue{}}
	if len(plan.sourceGroupIDs) == 0 {
		return result, nil
	}
	lookupIDs := make(map[string]bool, len(plan.sourceGroupIDs)+len(mappings))
	for _, id := range plan.sourceGroupIDs {
		lookupIDs[id] = true
	}
	for _, id := range mappings {
		lookupIDs[id] = true
	}
	query := `SELECT ` + permissionGroupColumns + ` FROM tenant_permission_groups
		WHERE tenant_id = $1 AND id = ANY($2::text[]) AND (space_id IS NULL OR space_id = $3)
		ORDER BY id`
	if write {
		query += " FOR SHARE"
	}
	rows, err := queryRows(ctx, tx, scanTenantPermissionGroup, query, tenantID, slices.Sorted(maps.Keys(lookupIDs)), spaceID)
	if err != nil {
		return projectCreationGroupPreview{}, err
	}
	groups := indexBy(rows, func(group TenantPermissionGroupSummary) string { return group.ID })
	effective := make(map[string]TenantPermissionGroupSummary, len(plan.sourceGroupIDs))
	var implicitMissing bool
	for _, sourceID := range plan.sourceGroupIDs {
		source, sourceExists := groups[sourceID]
		targetID, explicit := mappings[sourceID]
		if !explicit {
			targetID = sourceID
		}
		target, targetExists := groups[targetID]
		if plan.definition != nil {
			result.bindings = append(result.bindings, ProjectCreationGroupBinding{
				SourceGroupID: sourceID, SourceName: source.Name, SourceActive: source.Active, SourceAvailable: sourceExists,
				TargetGroupID: targetID, TargetName: target.Name, TargetActive: target.Active, TargetAvailable: targetExists,
			})
		}
		if targetExists {
			effective[targetID] = target
		}
		if explicit && (!targetExists || !target.Active) {
			sourceName := source.Name
			if sourceName == "" {
				sourceName = sourceID
			}
			result.issues = append(result.issues, ConfigurationIssue{Code: "project_creation_group_mapping_target_unavailable",
				Message: "来源权限组「" + sourceName + "」须映射到目标空间可用的启用权限组"})
			result.blocked = true
		} else if !targetExists {
			implicitMissing = true
		}
	}
	if implicitMissing {
		result.issues = append(result.issues, ConfigurationIssue{Code: "project_creation_permission_group_missing", Message: "部分配置引用的权限组在目标空间中不可用"})
		result.blocked = true
	}
	for _, id := range slices.Sorted(maps.Keys(effective)) {
		group := effective[id]
		result.targets = append(result.targets, group)
		// An inactive group still used by an unmapped reference remains an advisory.
		if _, explicitlyMapped := mappings[id]; !group.Active && !explicitlyMapped {
			if _, referenced := slices.BinarySearch(plan.sourceGroupIDs, id); referenced {
				result.advisories = append(result.advisories, ConfigurationIssue{Code: "project_creation_permission_group_inactive",
					Message: "权限组「" + group.Name + "」已停用，基于该组的授权在新项目中不生效"})
			}
		}
	}
	return result, nil
}
