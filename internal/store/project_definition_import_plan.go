package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type ProjectTemplateImportRename struct {
	ProjectTemplateImportReference
	TargetKey  string `json:"targetKey,omitempty"`
	TargetName string `json:"targetName"`
}

type ProjectTemplateImportItem struct {
	ProjectTemplateImportReference
	Key            string                           `json:"key,omitempty"`
	Name           string                           `json:"name"`
	TargetID       string                           `json:"targetId"`
	TargetKey      string                           `json:"targetKey,omitempty"`
	TargetName     string                           `json:"targetName"`
	Selected       bool                             `json:"selected"`
	Action         string                           `json:"action"`
	ConflictReason string                           `json:"conflictReason,omitempty"`
	Dependencies   []ProjectTemplateImportReference `json:"dependencies"`
}

func planTemplateImportComponents(sourceComponents, targetComponents []projectImportComponent, selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename) ([]projectImportComponent, []projectImportComponent, []ProjectTemplateImportItem, error) {
	sourceByID := make(map[ProjectTemplateImportReference]projectImportComponent, len(sourceComponents))
	for _, component := range sourceComponents {
		sourceByID[component.Ref] = component
	}
	selected, included, err := projectImportSelection(sourceByID, selections)
	if err != nil {
		return nil, nil, nil, err
	}
	renameByID, err := projectImportRenames(sourceByID, included, renames)
	if err != nil {
		return nil, nil, nil, err
	}

	targetByID := make(map[ProjectTemplateImportReference]projectImportComponent, len(targetComponents))
	targetByKey := make(map[ProjectTemplateImportReference]string)
	occupied := make(map[string][]projectImportComponent)
	for _, component := range targetComponents {
		targetByID[component.Ref] = component
		occupied[component.Ref.Kind] = append(occupied[component.Ref.Kind], component)
		if component.Key != "" {
			targetByKey[ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: component.Key}] = component.Ref.ID
		}
	}
	ids := make(map[ProjectTemplateImportReference]string, len(included))
	for ref := range included {
		if rename, ok := renameByID[ref]; ok {
			ids[ref] = renamedProjectImportID(rename)
			continue
		}
		component := sourceByID[ref]
		if _, exists := targetByID[ref]; !exists && component.Key != "" {
			if targetID, matches := targetByKey[ProjectTemplateImportReference{Kind: ref.Kind, ID: component.Key}]; matches {
				// Rewritten content is checked against this candidate below.
				ids[ref] = targetID
			}
		}
	}

	added := make([]projectImportComponent, 0, len(included))
	imported := make([]projectImportComponent, 0, len(included))
	items := make([]ProjectTemplateImportItem, 0, len(included))
	claimed := make(map[ProjectTemplateImportReference]bool, len(included))
	for _, component := range sourceComponents {
		ref := component.Ref
		if !included[ref] {
			continue
		}
		key, name := component.Key, component.Name
		if rename, ok := renameByID[ref]; ok {
			key, name = rename.TargetKey, rename.TargetName
		}
		candidate := rewriteProjectImportComponent(component, ids, key, name)
		item := ProjectTemplateImportItem{
			ProjectTemplateImportReference: ref, Key: component.Key, Name: component.Name,
			TargetID: candidate.Ref.ID, TargetKey: candidate.Key, TargetName: candidate.Name,
			Selected: selected[ref], Dependencies: append([]ProjectTemplateImportReference{}, component.Dependencies...),
		}
		if claimed[candidate.Ref] {
			item.ConflictReason = "id_in_use"
		} else if existing, ok := targetByID[candidate.Ref]; ok {
			equivalent, err := equivalentProjectImportDefinitions(existing.Definition, candidate.Definition)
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
				item.ConflictReason = projectImportConflict(candidate, occupied[ref.Kind])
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

func projectImportSelection(source map[ProjectTemplateImportReference]projectImportComponent, selections []ProjectTemplateImportReference) (map[ProjectTemplateImportReference]bool, map[ProjectTemplateImportReference]bool, error) {
	if len(selections) == 0 {
		return nil, nil, invalid("invalid_project_template_import", "至少选择一项要导入的配置")
	}
	selected := make(map[ProjectTemplateImportReference]bool, len(selections))
	for _, ref := range selections {
		if _, found := source[ref]; !found || selected[ref] {
			return nil, nil, invalid("invalid_project_template_import", "导入选择必须引用来源版本中的不同配置项")
		}
		selected[ref] = true
	}
	queue := slices.Clone(selections)
	included := make(map[ProjectTemplateImportReference]bool)
	for i := 0; i < len(queue); i++ {
		ref := queue[i]
		if included[ref] {
			continue
		}
		component, found := source[ref]
		if !found {
			return nil, nil, invalid("invalid_project_template_import_dependency", "来源版本缺少导入项引用的配置")
		}
		included[ref] = true
		queue = append(queue, component.Dependencies...)
	}
	return selected, included, nil
}

func projectImportRenames(source map[ProjectTemplateImportReference]projectImportComponent, included map[ProjectTemplateImportReference]bool, renames []ProjectTemplateImportRename) (map[ProjectTemplateImportReference]ProjectTemplateImportRename, error) {
	result := make(map[ProjectTemplateImportReference]ProjectTemplateImportRename, len(renames))
	for _, rename := range renames {
		ref := rename.ProjectTemplateImportReference
		component := source[ref]
		_, duplicate := result[ref]
		if !included[ref] || duplicate {
			return nil, invalid("invalid_project_template_import_rename", "重命名须引用本次导入中的不同配置项")
		}
		rename.TargetKey = strings.TrimSpace(rename.TargetKey)
		rename.TargetName = strings.TrimSpace(rename.TargetName)
		keyValid := (component.Key != "" && configIdentifier.MatchString(rename.TargetKey)) ||
			(component.Key == "" && rename.TargetKey == "")
		if !keyValid || !configText(rename.TargetName, 120) {
			return nil, invalid("invalid_project_template_import_rename", "请提供有效的新配置名称和键")
		}
		result[ref] = rename
	}
	return result, nil
}

func renamedProjectImportID(rename ProjectTemplateImportRename) string {
	if rename.Kind == projectDefinitionReviewElement {
		return rename.TargetKey
	}
	identity := strings.Join([]string{"ones:space-template-component", rename.Kind, rename.ID, rename.TargetKey, rename.TargetName}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(identity)).String()
}

func equivalentProjectImportDefinitions(left, right any) (bool, error) {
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

func projectImportConflict(candidate projectImportComponent, occupied []projectImportComponent) string {
	keyConflict, nameConflict := false, false
	for _, existing := range occupied {
		if strings.EqualFold(candidate.Ref.ID, existing.Ref.ID) {
			return "id_in_use"
		}
		if candidate.Key != "" && strings.EqualFold(candidate.Key, existing.Key) {
			keyConflict = true
		}
		if candidate.Ref.Kind != projectDefinitionReviewElement && strings.EqualFold(strings.TrimSpace(candidate.Name), strings.TrimSpace(existing.Name)) {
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
