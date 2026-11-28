package store

// SpaceTemplateSyncMapping preserves a source definition's target identity across
// synchronizations. A non-empty target name records an explicit rename.
type SpaceTemplateSyncMapping struct {
	SpaceDefinitionRef
	TargetID   string `json:"targetId"`
	TargetKey  string `json:"targetKey,omitempty"`
	TargetName string `json:"targetName,omitempty"`
}

func planSpaceTemplateSync(source, target SpaceConfiguration, selections []SpaceDefinitionRef, mappings []SpaceTemplateSyncMapping, owned []SpaceDefinitionRef, reserved map[SpaceDefinitionRef]bool) (SpaceConfiguration, SpaceConfiguration, []SpaceTemplateSyncMapping, []SpaceDefinitionRef, error) {
	sourceComponents := spaceImportComponents(source)
	sourceByID := spaceSyncComponentIndex(sourceComponents)
	for _, ref := range selections {
		if _, found := sourceByID[ref]; !found {
			return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, conflict("space_template_sync_source_missing", "来源新版移除了联动所选配置，请检查来源或解除联动")
		}
	}
	_, included, err := spaceImportSelection(sourceByID, selections)
	if err != nil {
		return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, err
	}

	targetComponents := spaceImportComponents(target)
	targetByID := spaceSyncComponentIndex(targetComponents)
	bySource, targetSources, err := indexSpaceSyncMappings(mappings)
	if err != nil {
		return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, err
	}
	ownedIDs := make(map[SpaceDefinitionRef]bool, len(owned))
	for _, ref := range owned {
		if _, exists := targetByID[ref]; !exists || targetSources[ref].ID == "" || reserved[ref] || ownedIDs[ref] {
			return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, invalidSpaceSyncOwnership()
		}
		ownedIDs[ref] = true
	}
	localByKey := make(map[SpaceDefinitionRef]string)
	occupied := make(map[string][]spaceImportComponent)
	for _, component := range targetComponents {
		if ownedIDs[component.Ref] {
			continue
		}
		if component.Key != "" {
			localByKey[SpaceDefinitionRef{Kind: component.Ref.Kind, ID: component.Key}] = component.Ref.ID
		}
		occupied[component.Ref.Kind] = append(occupied[component.Ref.Kind], component)
	}

	// Allocate all target identities before rewriting cyclic references.
	nextMappings := append(make([]SpaceTemplateSyncMapping, 0, len(mappings)), mappings...)
	ids := make(map[SpaceDefinitionRef]string, len(included))
	for _, component := range sourceComponents {
		ref := component.Ref
		if !included[ref] {
			continue
		}
		mapping, exists := bySource[ref]
		if !exists {
			mapping = SpaceTemplateSyncMapping{SpaceDefinitionRef: ref, TargetID: ref.ID}
			if _, inUse := targetByID[ref]; !inUse && component.Key != "" {
				if id := localByKey[SpaceDefinitionRef{Kind: ref.Kind, ID: component.Key}]; id != "" {
					mapping.TargetID = id
				}
			}
			nextMappings = append(nextMappings, mapping)
			bySource[ref] = mapping
		}
		targetRef := SpaceDefinitionRef{Kind: ref.Kind, ID: mapping.TargetID}
		if reserved[targetRef] || (targetSources[targetRef].ID != "" && targetSources[targetRef] != ref) {
			return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, spaceSyncComponentConflict(component.Name)
		}
		targetSources[targetRef], ids[ref] = ref, mapping.TargetID
	}

	imported := SpaceConfiguration{Revision: target.Revision}
	imported.initializeLists()
	candidates := make(map[SpaceDefinitionRef]spaceImportComponent, len(included))
	claims := make([]SpaceDefinitionRef, 0, len(included))
	for _, component := range sourceComponents {
		ref := component.Ref
		if !included[ref] {
			continue
		}
		key, name := component.Key, component.Name
		if mapping := bySource[ref]; mapping.TargetName != "" {
			key, name = mapping.TargetKey, mapping.TargetName
		}
		candidate := rewriteSpaceImportComponent(component, ids, key, name)
		// A link may replace only a definition it currently owns. A previously
		// unowned definition can join the link only if it is already equivalent.
		if previous, exists := targetByID[candidate.Ref]; exists && !ownedIDs[candidate.Ref] {
			ok, err := equivalentSpaceImportDefinitions(previous.Definition, candidate.Definition)
			if err != nil {
				return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, err
			}
			if !ok {
				return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, spaceSyncComponentConflict(component.Name)
			}
		} else {
			if spaceImportConflict(candidate, occupied[ref.Kind]) != "" {
				return SpaceConfiguration{}, SpaceConfiguration{}, nil, nil, spaceSyncComponentConflict(component.Name)
			}
			occupied[ref.Kind] = append(occupied[ref.Kind], candidate)
		}
		candidates[candidate.Ref] = candidate
		claims = append(claims, candidate.Ref)
		appendSpaceImportComponent(&imported, candidate)
	}

	next := SpaceConfiguration{Revision: target.Revision}
	next.initializeLists()
	for _, component := range targetComponents {
		if candidate, included := candidates[component.Ref]; included {
			appendSpaceImportComponent(&next, candidate)
		} else if !ownedIDs[component.Ref] {
			appendSpaceImportComponent(&next, component)
		}
	}
	for _, ref := range claims {
		if _, exists := targetByID[ref]; !exists {
			appendSpaceImportComponent(&next, candidates[ref])
		}
	}
	return next, imported, nextMappings, claims, nil
}

func spaceSyncComponentIndex(components []spaceImportComponent) map[SpaceDefinitionRef]spaceImportComponent {
	index := make(map[SpaceDefinitionRef]spaceImportComponent, len(components))
	for _, component := range components {
		index[component.Ref] = component
	}
	return index
}

func indexSpaceSyncMappings(mappings []SpaceTemplateSyncMapping) (map[SpaceDefinitionRef]SpaceTemplateSyncMapping, map[SpaceDefinitionRef]SpaceDefinitionRef, error) {
	bySource := make(map[SpaceDefinitionRef]SpaceTemplateSyncMapping, len(mappings))
	targetSources := make(map[SpaceDefinitionRef]SpaceDefinitionRef, len(mappings))
	for _, mapping := range mappings {
		source := mapping.SpaceDefinitionRef
		target := SpaceDefinitionRef{Kind: source.Kind, ID: mapping.TargetID}
		if !configIdentifier.MatchString(source.ID) || !configIdentifier.MatchString(mapping.TargetID) ||
			bySource[source].ID != "" || targetSources[target].ID != "" {
			return nil, nil, invalidSpaceSyncOwnership()
		}
		bySource[source], targetSources[target] = mapping, source
	}
	return bySource, targetSources, nil
}

func spaceSyncComponentConflict(name string) error {
	return conflict("space_template_sync_conflict", "配置「"+name+"」与目标空间或其他联动冲突")
}

func invalidSpaceSyncOwnership() error {
	return conflict("space_template_sync_ownership", "联动配置的映射或所有权不一致，请检查后再试")
}
