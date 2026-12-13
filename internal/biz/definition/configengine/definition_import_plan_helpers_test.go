package configengine

// planDefinitionImport runs the template import planner on definitions alone and returns the merged
// target, the imported subset, and the per-component plan.
func planDefinitionImport(source, target ProjectDefinition, selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename) (ProjectDefinition, ProjectDefinition, []ProjectTemplateImportItem, error) {
	merged, items, err := planProjectTemplateImport(projectTemplateContents{definition: source}, projectTemplateContents{definition: target}, selections, renames)
	if err != nil {
		return ProjectDefinition{}, ProjectDefinition{}, nil, err
	}
	return merged.definition, projectTemplateImportSubset(merged, items).definition, items, nil
}
