package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

// projectTemplateSnapshot is a stored template version: its own definition plus project content.
type projectTemplateSnapshot struct {
	Modules             []Module                        `json:"modules"`
	TaskTemplates       []TaskTemplate                  `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate            `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries            `json:"recordNumberSeries,omitzero"`
	SharedViews         []ProjectTemplateSharedView     `json:"sharedViews,omitempty"`
	Definition          definitionbiz.ProjectDefinition `json:"definition"`
}

func normalizeProjectTemplateTitle(name, description *string) error {
	*name, *description = strings.TrimSpace(*name), strings.TrimSpace(*description)
	if !configText(*name, 120) || (*description != "" && !configText(*description, 500)) {
		return invalid("invalid_template", "模板名称须为 1 至 120 字，说明最多 500 字")
	}
	return nil
}

// projectTemplateContents is a template version in memory. config is materialized from the
// template's own definition and carries its project content.
type projectTemplateContents struct {
	config                      definitionbiz.ProjectConfig
	definition                  definitionbiz.ProjectDefinition
	views                       []ProjectTemplateSharedView
	sourceProjectConfigRevision int64
}

func (contents projectTemplateContents) bundle() TemplateBundle {
	return TemplateBundle{
		Config:     contents.config,
		Definition: contents.definition,
		Views:      contents.views,
	}
}

func contentsFromBundle(bundle TemplateBundle) projectTemplateContents {
	return projectTemplateContents{
		config:     bundle.Config,
		definition: bundle.Definition,
		views:      bundle.Views,
	}
}

func (contents projectTemplateContents) snapshot() ([]byte, error) {
	definition := contents.definition
	definition.Revision = 0
	return json.Marshal(projectTemplateSnapshot{
		Modules:             contents.config.Modules,
		TaskTemplates:       contents.config.TaskTemplates,
		SharedViews:         contents.views,
		AutomationTemplates: contents.config.AutomationTemplates,
		RecordNumberSeries:  contents.config.RecordNumberSeries,
		Definition:          definition,
	})
}

func decodeProjectTemplateSnapshot(raw []byte) (projectTemplateContents, error) {
	var snapshot projectTemplateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	if err := configengine.NormalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
		return projectTemplateContents{}, err
	}
	for i := range snapshot.AutomationTemplates {
		snapshot.AutomationTemplates[i].SyncActions()
	}
	return projectTemplateContentsFor(snapshot.Definition, snapshot.Modules, snapshot.TaskTemplates,
		snapshot.AutomationTemplates, snapshot.RecordNumberSeries, snapshot.SharedViews), nil
}

func projectTemplateContentsFor(definition definitionbiz.ProjectDefinition, modules []Module, tasks []TaskTemplate,
	automations []AutomationTemplate, series []RecordNumberSeries, views []ProjectTemplateSharedView,
) projectTemplateContents {
	config := configengine.MaterializeProjectDefinition(definition)
	config.Modules, config.TaskTemplates = modules, tasks
	config.AutomationTemplates, config.RecordNumberSeries = automations, series
	return projectTemplateContents{config: config, definition: definition, views: views}
}

func (contents *projectTemplateContents) applyDraftEdits(input definitionbiz.SaveProjectTemplateDraftInput) error {
	if input.Definition != nil {
		// A template's definition has no revision of its own: the draft revision tracks edits.
		definition := *input.Definition
		definition.Revision = 0
		if err := configengine.NormalizeProjectDefinition(&definition); err != nil {
			return err
		}
		serialized, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		if len(serialized) > maxProjectDefinitionBytes {
			return invalid("project_definition_limit", "模板定义草稿超出 1 MiB 上限")
		}
		*contents = projectTemplateContentsFor(definition, contents.config.Modules, contents.config.TaskTemplates,
			contents.config.AutomationTemplates, contents.config.RecordNumberSeries, contents.views)
	}
	if input.Modules != nil {
		contents.config.Modules = slices.Clone(*input.Modules)
	}
	if input.TaskTemplates != nil {
		contents.config.TaskTemplates = slices.Clone(*input.TaskTemplates)
		if err := configengine.NormalizeTaskTemplateDraftEdits(contents.config.TaskTemplates); err != nil {
			return err
		}
	}
	if input.SharedViews != nil {
		if len(*input.SharedViews) > 160 {
			return invalid("invalid_template_shared_views", "模板最多可编辑 160 个共享视图")
		}
		contents.views = slices.Clone(*input.SharedViews)
		if err := configengine.NormalizeTemplateDraftSharedViews(contents.views); err != nil {
			return err
		}
	}
	if input.AutomationTemplates != nil {
		contents.config.AutomationTemplates = slices.Clone(*input.AutomationTemplates)
		if err := configengine.NormalizeAutomationTemplates(contents.config.AutomationTemplates); err != nil {
			return err
		}
	}
	if input.RecordNumberSeries != nil {
		var err error
		contents.config.RecordNumberSeries, err = configengine.NormalizeRecordNumberSeries(*input.RecordNumberSeries, nil)
		if err != nil {
			return err
		}
	}
	// Structural editing can temporarily leave references unresolved; publication validates the
	// complete definition graph.
	var err error
	contents.config.TaskTemplates, err = configengine.MaterializeTaskTemplateResources(contents.config.TaskTemplates, &contents.definition, false)
	return err
}

func (contents *projectTemplateContents) validate() error {
	definition := &contents.definition
	templates, err := configengine.MaterializeTaskTemplateResources(contents.config.TaskTemplates, definition, true)
	if err != nil {
		return err
	}
	contents.config.TaskTemplates = templates
	config, err := configengine.NormalizeConfigWithCatalog(contents.config, definition)
	if err != nil {
		return err
	}
	contents.config = config
	if err := configengine.ValidateTaskTemplateCreateForms(contents.definition, config.TaskTemplates); err != nil {
		return err
	}
	return configengine.ValidateTemplatePublicationViews(config, definition, contents.views)
}

func (contents *projectTemplateContents) validateForPublication(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) error {
	if err := validateProjectPublicationInScope(ctx, tx, tenantID, spaceID, contents.definition); err != nil {
		return err
	}
	if err := contents.validate(); err != nil {
		return err
	}
	if err := configengine.ValidateAutomationTemplates(contents.config.AutomationTemplates, contents.config.Types, &contents.definition); err != nil {
		return err
	}
	return validateModuleVisibilityGroups(ctx, tx, tenantID, spaceID, contents.config.Modules)
}

func validateSpaceActionPolicyGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config definitionbiz.ProjectDefinition) error {
	var groupIDs []string
	for _, kind := range config.Types {
		if kind.ActionPolicy == nil {
			continue
		}
		for _, rule := range kind.ActionPolicy.Rules() {
			if rule != nil {
				groupIDs = append(groupIDs, rule.GroupIDs...)
			}
		}
	}
	valid, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, groupIDs)
	if err == nil && !valid {
		return invalid("invalid_work_item_action_policy", "操作权限组须为当前租户的全局组或当前空间的自定义组")
	}
	return err
}

func validateSpaceReadWriteGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config definitionbiz.ProjectDefinition) error {
	var ids []string
	for _, kind := range config.Types {
		ids = append(ids, kind.ReadGroupIDs...)
		for _, rule := range kind.VisibilityRules {
			ids = append(ids, rule.GroupIDs...)
		}
		for _, field := range kind.FieldBindings {
			ids = append(ids, field.ReadGroupIDs...)
			ids = append(ids, field.WriteGroupIDs...)
		}
	}
	valid, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, ids)
	if err == nil && !valid {
		return invalid("invalid_permission_group_references", "工作项与字段权限组须为当前租户的全局组或当前空间的自定义组")
	}
	return err
}

func validateModuleVisibilityGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, modules []Module) error {
	exists, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, moduleVisibilityGroupIDs(modules))
	if err != nil {
		return err
	}
	if !exists {
		return invalid("invalid_module_visibility", "模块可见权限组须为当前租户的全局组或当前空间的自定义组")
	}
	return nil
}

func (contents projectTemplateContents) preview(includeRestricted bool) (definitionbiz.ProjectConfig, *definitionbiz.ProjectDefinition, []ProjectTemplateSharedView) {
	return configengine.RedactTemplatePreview(includeRestricted, contents.bundle())
}
