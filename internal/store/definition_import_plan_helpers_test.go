package store

// planDefinitionImport runs the template import planner on definitions alone and returns the merged
// target, the imported subset, and the per-component plan.
func planDefinitionImport(source, target SpaceConfiguration, selections []SpaceDefinitionRef, renames []SpaceTemplateImportRename) (SpaceConfiguration, SpaceConfiguration, []SpaceTemplateImportItem, error) {
	merged, items, err := planProjectTemplateImport(projectTemplateContents{definition: source}, projectTemplateContents{definition: target}, selections, renames)
	if err != nil {
		return SpaceConfiguration{}, SpaceConfiguration{}, nil, err
	}
	return merged.definition, projectTemplateImportSubset(merged, items).definition, items, nil
}
