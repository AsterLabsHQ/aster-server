package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type SpaceTemplateImportRename struct {
	SpaceDefinitionRef
	TargetKey  string `json:"targetKey,omitempty"`
	TargetName string `json:"targetName"`
}

type SpaceTemplateImportItem struct {
	SpaceDefinitionRef
	Key            string               `json:"key,omitempty"`
	Name           string               `json:"name"`
	TargetID       string               `json:"targetId"`
	TargetKey      string               `json:"targetKey,omitempty"`
	TargetName     string               `json:"targetName"`
	Selected       bool                 `json:"selected"`
	Action         string               `json:"action"`
	ConflictReason string               `json:"conflictReason,omitempty"`
	Dependencies   []SpaceDefinitionRef `json:"dependencies"`
}

func planSpaceTemplateImport(source, target SpaceConfiguration, selections []SpaceDefinitionRef, renames []SpaceTemplateImportRename) (SpaceConfiguration, SpaceConfiguration, []SpaceTemplateImportItem, error) {
	targetComponents := spaceImportComponents(target)
	added, imported, items, err := planTemplateImportComponents(spaceImportComponents(source), targetComponents, selections, renames)
	if err != nil {
		return SpaceConfiguration{}, SpaceConfiguration{}, nil, err
	}
	merged := SpaceConfiguration{
		Revision: target.Revision,
		Types:    slices.Clone(target.Types[:0]), Fields: slices.Clone(target.Fields[:0]), Roles: slices.Clone(target.Roles[:0]),
		Workflows: slices.Clone(target.Workflows[:0]), Forms: slices.Clone(target.Forms[:0]),
		Relations: slices.Clone(target.Relations[:0]), Rollups: slices.Clone(target.Rollups[:0]),
		AggregateFields: slices.Clone(target.AggregateFields[:0]),
	}
	for _, component := range targetComponents {
		appendSpaceImportComponent(&merged, component)
	}
	for _, component := range added {
		appendSpaceImportComponent(&merged, component)
	}
	selected := SpaceConfiguration{Revision: target.Revision}
	selected.initializeLists()
	for _, component := range imported {
		appendSpaceImportComponent(&selected, component)
	}
	return merged, selected, items, nil
}

func planTemplateImportComponents(sourceComponents, targetComponents []spaceImportComponent, selections []SpaceDefinitionRef, renames []SpaceTemplateImportRename) ([]spaceImportComponent, []spaceImportComponent, []SpaceTemplateImportItem, error) {
	sourceByID := make(map[SpaceDefinitionRef]spaceImportComponent, len(sourceComponents))
	for _, component := range sourceComponents {
		sourceByID[component.Ref] = component
	}
	selected, included, err := spaceImportSelection(sourceByID, selections)
	if err != nil {
		return nil, nil, nil, err
	}
	renameByID, err := spaceImportRenames(sourceByID, included, renames)
	if err != nil {
		return nil, nil, nil, err
	}

	targetByID := make(map[SpaceDefinitionRef]spaceImportComponent, len(targetComponents))
	targetByKey := make(map[SpaceDefinitionRef]string)
	occupied := make(map[string][]spaceImportComponent)
	for _, component := range targetComponents {
		targetByID[component.Ref] = component
		occupied[component.Ref.Kind] = append(occupied[component.Ref.Kind], component)
		if component.Key != "" {
			targetByKey[SpaceDefinitionRef{Kind: component.Ref.Kind, ID: component.Key}] = component.Ref.ID
		}
	}
	ids := make(map[SpaceDefinitionRef]string, len(included))
	for ref := range included {
		if rename, ok := renameByID[ref]; ok {
			ids[ref] = renamedSpaceImportID(rename)
			continue
		}
		component := sourceByID[ref]
		if _, exists := targetByID[ref]; !exists && component.Key != "" {
			if targetID, matches := targetByKey[SpaceDefinitionRef{Kind: ref.Kind, ID: component.Key}]; matches {
				// Rewritten content is checked against this candidate below.
				ids[ref] = targetID
			}
		}
	}

	added := make([]spaceImportComponent, 0, len(included))
	imported := make([]spaceImportComponent, 0, len(included))
	items := make([]SpaceTemplateImportItem, 0, len(included))
	claimed := make(map[SpaceDefinitionRef]bool, len(included))
	for _, component := range sourceComponents {
		ref := component.Ref
		if !included[ref] {
			continue
		}
		key, name := component.Key, component.Name
		if rename, ok := renameByID[ref]; ok {
			key, name = rename.TargetKey, rename.TargetName
		}
		candidate := rewriteSpaceImportComponent(component, ids, key, name)
		item := SpaceTemplateImportItem{
			SpaceDefinitionRef: ref, Key: component.Key, Name: component.Name,
			TargetID: candidate.Ref.ID, TargetKey: candidate.Key, TargetName: candidate.Name,
			Selected: selected[ref], Dependencies: append([]SpaceDefinitionRef{}, component.Dependencies...),
		}
		if claimed[candidate.Ref] {
			item.ConflictReason = "id_in_use"
		} else if existing, ok := targetByID[candidate.Ref]; ok {
			equivalent, err := equivalentSpaceImportDefinitions(existing.Definition, candidate.Definition)
			if err != nil {
				return nil, nil, nil, err
			}
			if equivalent {
				item.Action = "reuse"
			} else if _, renamed := renameByID[ref]; !renamed && candidate.Ref != ref {
				item.ConflictReason = "key_in_use"
			}
		}
		if item.Action == "" {
			if item.ConflictReason == "" {
				item.ConflictReason = spaceImportConflict(candidate, occupied[ref.Kind])
			}
			if item.ConflictReason == "" {
				item.Action = "add"
				occupied[ref.Kind] = append(occupied[ref.Kind], candidate)
				added = append(added, candidate)
			} else {
				item.Action = "conflict"
			}
		}
		if item.Action != "conflict" {
			claimed[candidate.Ref] = true
			imported = append(imported, candidate)
		}
		items = append(items, item)
	}
	return added, imported, items, nil
}

func spaceImportSelection(source map[SpaceDefinitionRef]spaceImportComponent, selections []SpaceDefinitionRef) (map[SpaceDefinitionRef]bool, map[SpaceDefinitionRef]bool, error) {
	if len(selections) == 0 {
		return nil, nil, invalid("invalid_space_template_import", "至少选择一项要导入的配置")
	}
	selected := make(map[SpaceDefinitionRef]bool, len(selections))
	for _, ref := range selections {
		if _, found := source[ref]; !found || selected[ref] {
			return nil, nil, invalid("invalid_space_template_import", "导入选择必须引用来源版本中的不同配置项")
		}
		selected[ref] = true
	}
	queue := slices.Clone(selections)
	included := make(map[SpaceDefinitionRef]bool)
	for i := 0; i < len(queue); i++ {
		ref := queue[i]
		if included[ref] {
			continue
		}
		component, found := source[ref]
		if !found {
			return nil, nil, invalid("invalid_space_template_import_dependency", "来源版本缺少导入项引用的配置")
		}
		included[ref] = true
		queue = append(queue, component.Dependencies...)
	}
	return selected, included, nil
}

func spaceImportRenames(source map[SpaceDefinitionRef]spaceImportComponent, included map[SpaceDefinitionRef]bool, renames []SpaceTemplateImportRename) (map[SpaceDefinitionRef]SpaceTemplateImportRename, error) {
	result := make(map[SpaceDefinitionRef]SpaceTemplateImportRename, len(renames))
	for _, rename := range renames {
		ref := rename.SpaceDefinitionRef
		component := source[ref]
		_, duplicate := result[ref]
		if !included[ref] || duplicate {
			return nil, invalid("invalid_space_template_import_rename", "重命名须引用本次导入中的不同配置项")
		}
		rename.TargetKey = strings.TrimSpace(rename.TargetKey)
		rename.TargetName = strings.TrimSpace(rename.TargetName)
		keyValid := (component.Key != "" && configIdentifier.MatchString(rename.TargetKey)) ||
			(component.Key == "" && rename.TargetKey == "")
		if !keyValid || !configText(rename.TargetName, 120) {
			return nil, invalid("invalid_space_template_import_rename", "请提供有效的新配置名称和键")
		}
		result[ref] = rename
	}
	return result, nil
}

func renamedSpaceImportID(rename SpaceTemplateImportRename) string {
	identity := strings.Join([]string{"ones:space-template-component", rename.Kind, rename.ID, rename.TargetKey, rename.TargetName}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(identity)).String()
}

func equivalentSpaceImportDefinitions(left, right any) (bool, error) {
	a, err := json.Marshal(left)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(right)
	if err != nil {
		return false, err
	}
	return bytes.Equal(a, b), nil
}

func spaceImportConflict(candidate spaceImportComponent, occupied []spaceImportComponent) string {
	keyConflict, nameConflict := false, false
	for _, existing := range occupied {
		if strings.EqualFold(candidate.Ref.ID, existing.Ref.ID) {
			return "id_in_use"
		}
		if candidate.Key != "" && strings.EqualFold(candidate.Key, existing.Key) {
			keyConflict = true
		}
		if strings.EqualFold(strings.TrimSpace(candidate.Name), strings.TrimSpace(existing.Name)) {
			nameConflict = true
		}
	}
	if keyConflict {
		return "key_in_use"
	}
	if nameConflict {
		return "name_in_use"
	}
	return ""
}
