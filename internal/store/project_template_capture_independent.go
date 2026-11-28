package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Capture views and automation against the source first. When converting a
// legacy source, a newly named workflow must not make a formerly valid legacy
// action or filter disappear from the portable snapshot.
func promoteProjectTemplateCapture(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	template *Template, contents *projectTemplateContents,
) error {
	var definition SpaceConfiguration
	if contents.release != nil {
		definition = contents.release.Configuration
	} else {
		var err error
		definition, err = projectLegacyTemplateDefinition(tenantID, projectID, &contents.config)
		if err != nil {
			return err
		}
	}
	definition.Revision = 1
	definition.initializeLists()
	encoded, err := json.Marshal(definition)
	if err != nil {
		return err
	}
	if len(encoded) > maxSpaceConfigurationBytes {
		return invalid("space_configuration_limit", "模板定义草稿超出 1 MiB 上限")
	}
	contents.release = &SpaceRelease{Configuration: definition}
	contents.config.SpaceReleaseRevision, contents.config.DefinitionSource = 0, nil
	contents.independent = true
	template.SpaceReleaseRevision, template.IndependentDefinitions = 0, true
	return contents.validateForPublication(ctx, tx, tenantID, template.SpaceID)
}

func projectLegacyTemplateDefinition(tenantID, projectID string, config *ProjectConfig) (SpaceConfiguration, error) {
	// Current legacy project writes forbid definition-owned access policies.
	// Fail closed if an older row ever contains a policy this projection omits.
	for _, kind := range config.Types {
		if kind.ActionPolicy != nil || !projectTypeAccessIsOpen(kind) {
			return SpaceConfiguration{}, conflict("template_capture_legacy_access_incompatible", "旧项目包含无法原样采集的权限配置，请先发布项目独立定义")
		}
	}
	definition, err := projectSpaceDraft(tenantID, projectID, *config)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	workflowIDs := make(map[string]string, len(definition.Types))
	for _, kind := range definition.Types {
		workflowIDs[kind.ID] = kind.DefaultWorkflowID
	}
	for i := range config.AutomationTemplates {
		preset := &config.AutomationTemplates[i]
		workflowID := workflowIDs[preset.Trigger.TypeID]
		if preset.Action.Kind == automationTransitionStatus && preset.Action.WorkflowID == "" {
			preset.Action.WorkflowID = workflowID
		}
		if collection := preset.Trigger.Collection; collection != nil {
			for j := range collection.Filters {
				filter := &collection.Filters[j]
				if filter.Kind == automationCollectionFilterStatus && filter.WorkflowID == "" {
					filter.WorkflowID = workflowID
				}
			}
		}
	}
	projected := materializeProjectRelease(SpaceRelease{Configuration: definition})
	config.Types, config.Relations = projected.Types, projected.Relations
	return definition, nil
}
