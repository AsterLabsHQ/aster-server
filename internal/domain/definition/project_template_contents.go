package definition

import (
	"encoding/json"
)

// projectTemplateSnapshot is a stored template version: its own definition plus project content.
type projectTemplateSnapshot struct {
	Modules             []Module                    `json:"modules"`
	TaskTemplates       []TaskTemplate              `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate        `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries        `json:"recordNumberSeries,omitzero"`
	SharedViews         []ProjectTemplateSharedView `json:"sharedViews,omitempty"`
	Definition          ProjectDefinition           `json:"definition"`
}

// projectTemplateContents is a template version in memory. config is materialized from the
// template's own definition and carries its project content.
type projectTemplateContents struct {
	config     ProjectConfig
	definition ProjectDefinition
	views      []ProjectTemplateSharedView
}

func (contents projectTemplateContents) bundle() TemplateBundle {
	return TemplateBundle{
		Config:     contents.config,
		Definition: contents.definition,
		Views:      contents.views,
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

func decodeProjectTemplateSnapshot(runtime ConfigRuntime, raw []byte) (projectTemplateContents, error) {
	var snapshot projectTemplateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	if err := runtime.NormalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
		return projectTemplateContents{}, err
	}
	return projectTemplateContentsFor(runtime, snapshot.Definition, snapshot.Modules, snapshot.TaskTemplates,
		snapshot.AutomationTemplates, snapshot.RecordNumberSeries, snapshot.SharedViews), nil
}

func projectTemplateContentsFor(runtime ConfigRuntime, definition ProjectDefinition, modules []Module, tasks []TaskTemplate,
	automations []AutomationTemplate, series []RecordNumberSeries, views []ProjectTemplateSharedView,
) projectTemplateContents {
	config := runtime.MaterializeProjectDefinition(definition)
	config.Modules, config.TaskTemplates = modules, tasks
	config.AutomationTemplates, config.RecordNumberSeries = automations, series
	return projectTemplateContents{config: config, definition: definition, views: views}
}

func (contents projectTemplateContents) preview(runtime ConfigRuntime, includeRestricted bool) (ProjectConfig, *ProjectDefinition, []ProjectTemplateSharedView) {
	return runtime.RedactTemplatePreview(includeRestricted, contents.bundle())
}
