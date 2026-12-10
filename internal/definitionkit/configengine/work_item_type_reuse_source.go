package configengine

func workItemTypeReuseClosure(definition ProjectDefinition, typeID string) ([]projectImportComponent, error) {
	components := projectImportComponents(definition)
	index := definitionComponentIndex(components)
	root := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: typeID}
	if _, ok := index[root]; !ok {
		return nil, missing("work_item_type_reuse_source_type_missing", "来源版本不包含要复用的工作项类型")
	}
	_, selected, err := projectImportSelection(index, []ProjectTemplateImportReference{root})
	if err != nil {
		return nil, err
	}
	result := make([]projectImportComponent, 0, len(selected))
	for _, component := range components {
		if !selected[component.Ref] {
			continue
		}
		result = append(result, component)
	}
	return result, nil
}
