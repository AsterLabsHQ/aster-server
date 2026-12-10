package store

import (
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/workitemkit"
)

type (
	ProjectTemplateSharedView    = configengine.TemplateViewSnapshot
	projectImportComponent       = configengine.ImportComponent
	recordNodeConclusionEvidence = workitemkit.RecordNodeConclusionEvidence
)

const (
	projectDefinitionType              = configengine.ProjectDefinitionType
	projectDefinitionField             = configengine.ProjectDefinitionField
	projectDefinitionHierarchyTree     = configengine.ProjectDefinitionHierarchyTree
	projectDefinitionWorkflow          = configengine.ProjectDefinitionWorkflow
	projectTemplateComponentAutomation = configengine.ProjectTemplateComponentAutomation
	projectTemplateComponentSharedView = configengine.ProjectTemplateComponentSharedView
	rollupForward                      = configengine.RollupForward
)

func normalizeProjectDefinition(definition *ProjectDefinition) error {
	return configengine.NormalizeProjectDefinition(definition)
}

func normalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error) {
	return configengine.NormalizeConfigWithCatalog(config, definition)
}

func validateProjectPublication(config ProjectDefinition) error {
	return configengine.ValidateProjectPublication(config)
}

func visitProjectPublicationIssues(config ProjectDefinition, visit func(error, TemplatePublicationLocation) bool) {
	configengine.VisitProjectPublicationIssues(config, visit)
}

func validateProjectNodeFlowGraph(workflow ProjectWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	return configengine.ValidateProjectNodeFlowGraph(workflow, location)
}

func validateWorkItemActionPolicy(policy *WorkItemActionPolicy) error {
	return configengine.ValidateWorkItemActionPolicy(policy)
}

func validateWorkItemActionPolicyBindings(policy *WorkItemActionPolicy, boundRoles map[string]bool) error {
	return configengine.ValidateWorkItemActionPolicyBindings(policy, boundRoles)
}

func validateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error {
	return configengine.ValidateAutomationTemplates(templates, types, definition)
}

func projectImportComponents(definition ProjectDefinition) []projectImportComponent {
	return configengine.ProjectImportComponents(definition)
}

func rewriteProjectImportComponent(component projectImportComponent, ids map[ProjectTemplateImportReference]string, key, name string) projectImportComponent {
	return configengine.RewriteProjectImportComponent(component, ids, key, name)
}

func normalizeProjectRelatedViewSource(source *ProjectDetailRelatedViewSource) error {
	return configengine.NormalizeProjectRelatedViewSource(source)
}

func rewriteImportedTemplateAutomation(preset AutomationTemplate, id, name string, rewrite func(kind, id string) string) AutomationTemplate {
	return configengine.RewriteImportedTemplateAutomation(preset, id, name, rewrite)
}

func validateProjectTemplateView(view *ProjectTemplateSharedView, catalog viewCatalog, views map[string]ViewInput) error {
	return configengine.ValidateProjectTemplateView(view, configengine.ViewCatalog{
		Definition:       catalog.definition,
		Types:            catalog.types,
		Members:          catalog.members,
		BusinessLineIDs:  catalog.businessLineIDs,
		WorkflowStatuses: catalog.workflowStatuses,
		Historical:       catalog.historical,
	}, views)
}

func validateTemplateViewPortability(input ViewInput, catalog viewCatalog) error {
	return configengine.ValidateTemplateViewPortability(input, configengine.ViewCatalog{
		Definition:       catalog.definition,
		Types:            catalog.types,
		Members:          catalog.members,
		BusinessLineIDs:  catalog.businessLineIDs,
		WorkflowStatuses: catalog.workflowStatuses,
		Historical:       catalog.historical,
	})
}
