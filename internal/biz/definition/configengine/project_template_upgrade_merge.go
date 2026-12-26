package configengine

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type templateUpgradeValue struct {
	value   any
	present bool
}

type templateUpgradeMerger struct {
	resolutions map[string]string
	protected   map[string]bool
	resolved    map[string]bool
	changes     []ProjectTemplateUpgradeChange
}

var templateUpgradeDefinitionLists = []string{
	"types", "fields", "roles", "relations", "hierarchyTrees", "workflows", "forms", "rollups", "aggregateFields", "nodeResources", "taskResources", "reviewElements",
}

var templateUpgradeContentLists = []string{"modules", "taskTemplates", "sharedViews", "automationTemplates", "recordNumberSeries"}

// mergeTemplateUpgradeContents works on portable snapshots. The caller projects
// source-scoped settings, such as view identities, into the target project first.
func mergeTemplateUpgradeContents(base, local, incoming projectTemplateContents,
	resolutions map[string]string, protected map[string]bool) (projectTemplateContents, []ProjectTemplateUpgradeChange, error) {
	read := func(contents projectTemplateContents) (map[string]any, error) {
		raw, err := contents.snapshot()
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var snapshot map[string]any
		if err := decoder.Decode(&snapshot); err != nil {
			return nil, err
		}
		return snapshot, nil
	}
	old, err := read(base)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	current, err := read(local)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	target, err := read(incoming)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	merger := templateUpgradeMerger{
		resolutions: resolutions, protected: protected, resolved: make(map[string]bool), changes: []ProjectTemplateUpgradeChange{},
	}
	definition := map[string]any{"revision": 0}
	for _, key := range templateUpgradeDefinitionLists {
		path := "definition." + key
		idField := "id"
		if key == "reviewElements" {
			idField = "key"
		}
		result, err := merger.mergeTopLevelList("definition", path, idField,
			templateUpgradeMember(old["definition"].(map[string]any), key),
			templateUpgradeMember(current["definition"].(map[string]any), key),
			templateUpgradeMember(target["definition"].(map[string]any), key))
		if err != nil {
			return projectTemplateContents{}, nil, err
		}
		if result.present {
			definition[key] = result.value
		}
	}
	snapshot := map[string]any{"definition": definition}
	for _, section := range templateUpgradeContentLists {
		idField := "id"
		if section == "sharedViews" {
			idField = "sourceId"
		}
		result, err := merger.mergeTopLevelList(section, section, idField,
			templateUpgradeMember(old, section), templateUpgradeMember(current, section), templateUpgradeMember(target, section))
		if err != nil {
			return projectTemplateContents{}, nil, err
		}
		if result.present {
			snapshot[section] = result.value
		}
	}
	for id := range resolutions {
		if !merger.resolved[id] {
			return projectTemplateContents{}, nil, invalid("invalid_template_upgrade_resolution", "请选择预览中允许处理的冲突")
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	var merged projectTemplateSnapshot
	if err := json.Unmarshal(encoded, &merged); err != nil {
		return projectTemplateContents{}, nil, err
	}
	// Project-owned views may carry settings that are deliberately excluded
	// when saving portable template snapshots.
	result := projectTemplateContentsFor(merged.Definition, merged.Modules, merged.TaskTemplates, merged.AutomationTemplates,
		merged.RecordNumberSeries, merged.SharedViews)
	result.config.Revision, result.definition.Revision = local.config.Revision, local.definition.Revision
	result.sourceProjectConfigRevision = local.sourceProjectConfigRevision
	return result, merger.changes, nil
}

func templateUpgradeMember(object map[string]any, key string) templateUpgradeValue {
	value, present := object[key]
	return templateUpgradeValue{value: value, present: present}
}

type templateUpgradeList struct {
	order []string
	items map[string]templateUpgradeValue
}

func readTemplateUpgradeList(value templateUpgradeValue, idFields ...string) (templateUpgradeList, bool) {
	result := templateUpgradeList{items: make(map[string]templateUpgradeValue)}
	if !value.present || value.value == nil {
		return result, true
	}
	elements, valid := value.value.([]any)
	if !valid {
		return templateUpgradeList{}, false
	}
	for _, entry := range elements {
		object, _ := entry.(map[string]any)
		parts := make([]string, 0, len(idFields))
		for _, field := range idFields {
			part, _ := object[field].(string)
			if part == "" {
				return templateUpgradeList{}, false
			}
			parts = append(parts, part)
		}
		id := strings.Join(parts, ":")
		if result.items[id].present {
			return templateUpgradeList{}, false
		}
		result.order = append(result.order, id)
		result.items[id] = templateUpgradeValue{value: entry, present: true}
	}
	return result, true
}

func (merger *templateUpgradeMerger) mergeTopLevelList(section, path, idField string,
	base, local, incoming templateUpgradeValue) (templateUpgradeValue, error) {
	result, keyed, err := merger.mergeList(section, path, []string{idField}, base, local, incoming)
	if !keyed {
		return templateUpgradeValue{}, invalid("invalid_template_upgrade_snapshot", "配置包含缺少标识或标识重复的条目")
	}
	return result, err
}

func (merger *templateUpgradeMerger) mergeList(section, path string, idFields []string,
	base, local, incoming templateUpgradeValue) (templateUpgradeValue, bool, error) {
	old, oldOK := readTemplateUpgradeList(base, idFields...)
	current, currentOK := readTemplateUpgradeList(local, idFields...)
	target, targetOK := readTemplateUpgradeList(incoming, idFields...)
	if !oldOK || !currentOK || !targetOK {
		return templateUpgradeValue{}, false, nil
	}

	merged := make(map[string]templateUpgradeValue)
	for _, entries := range []templateUpgradeList{current, target, old} {
		for _, id := range entries.order {
			if _, seen := merged[id]; seen {
				continue
			}
			entry, err := merger.mergeItem(section, path+"/"+id, id, old.items[id], current.items[id], target.items[id])
			if err != nil {
				return templateUpgradeValue{}, true, err
			}
			merged[id] = entry
		}
	}
	order, err := merger.mergeOrder(section, path, old, current, target, merged)
	if err != nil {
		return templateUpgradeValue{}, true, err
	}
	if len(order) == 0 && !local.present && !incoming.present {
		return templateUpgradeValue{}, true, nil
	}
	if len(order) == 0 && local.value == nil && incoming.value == nil {
		return templateUpgradeValue{present: true}, true, nil
	}
	items := make([]any, 0, len(order))
	for _, id := range order {
		items = append(items, merged[id].value)
	}
	return templateUpgradeValue{present: true, value: items}, true, nil
}

func (merger *templateUpgradeMerger) mergeOrder(section, path string, base, local, incoming templateUpgradeList,
	merged map[string]templateUpgradeValue) ([]string, error) {
	shared := func(order []string) []string {
		sharedIDs := make([]string, 0, len(order))
		for _, id := range order {
			if base.items[id].present && local.items[id].present && incoming.items[id].present && merged[id].present {
				sharedIDs = append(sharedIDs, id)
			}
		}
		return sharedIDs
	}
	oldOrder, localOrder, templateOrder := shared(base.order), shared(local.order), shared(incoming.order)
	preferred, other := local.order, incoming.order
	if !slices.Equal(oldOrder, templateOrder) && !slices.Equal(localOrder, templateOrder) {
		change := ProjectTemplateUpgradeChange{
			ID: path + "/@order", Section: section, ObjectID: "@order", Name: "顺序", Action: "update", Fields: []string{"order"},
		}
		useTemplate := true
		if !slices.Equal(oldOrder, localOrder) {
			var err error
			useTemplate, err = merger.resolve(&change)
			if err != nil {
				return nil, err
			}
		}
		if useTemplate {
			preferred, other = other, preferred
		}
		merger.changes = append(merger.changes, change)
	}

	order := make([]string, 0, len(merged))
	for _, id := range preferred {
		if merged[id].present {
			order = append(order, id)
		}
	}
	for i, id := range other {
		if !merged[id].present || slices.Contains(order, id) {
			continue
		}
		position := len(order)
		// Keep additions near their preceding item when possible, or before
		// the next surviving item when no predecessor survives.
		var anchored bool
		for j := i - 1; j >= 0; j-- {
			if index := slices.Index(order, other[j]); index >= 0 {
				position, anchored = index+1, true
				break
			}
		}
		if !anchored {
			for _, next := range other[i+1:] {
				if index := slices.Index(order, next); index >= 0 {
					position = index
					break
				}
			}
		}
		order = slices.Insert(order, position, id)
	}
	return order, nil
}

func (merger *templateUpgradeMerger) mergeItem(section, path, id string,
	base, local, incoming templateUpgradeValue) (templateUpgradeValue, error) {
	if reflect.DeepEqual(base, incoming) {
		return local, nil
	}
	change := ProjectTemplateUpgradeChange{
		ID: path, Section: section, ObjectID: id, Name: templateUpgradeItemName(id, incoming, local, base), Fields: []string{},
	}
	switch {
	case reflect.DeepEqual(local, incoming):
		change.Action = "preserve"
		merger.changes = append(merger.changes, change)
		return local, nil
	case base.present && local.present && !incoming.present && merger.protected[path]:
		change.Action, change.Protected, change.Resolution = "preserve", true, "project"
		if resolution, provided := merger.resolutions[path]; provided {
			if resolution != "project" {
				return templateUpgradeValue{}, invalid("template_upgrade_item_in_use", "不能删除项目正在使用的配置")
			}
			merger.resolved[path] = true
		}
		merger.changes = append(merger.changes, change)
		return local, nil
	case !base.present || !local.present || !incoming.present:
		if !reflect.DeepEqual(base, local) {
			change.Fields = []string{"$"}
			useTemplate, err := merger.resolve(&change)
			if err != nil {
				return templateUpgradeValue{}, err
			}
			merger.changes = append(merger.changes, change)
			if !useTemplate {
				return local, nil
			}
			return incoming, nil
		}
		change.Action = "add"
		if !incoming.present {
			change.Action = "remove"
		}
		merger.changes = append(merger.changes, change)
		return incoming, nil
	}

	old, _ := base.value.(map[string]any)
	current, _ := local.value.(map[string]any)
	target, _ := incoming.value.(map[string]any)
	fields := templateUpgradeFields{path: path, section: section}
	result, err := merger.mergeFields(old, current, target, "", &fields)
	if err != nil {
		return templateUpgradeValue{}, err
	}
	if len(fields.conflicts) != 0 {
		change.Fields = fields.conflicts
		if _, err := merger.resolve(&change); err != nil {
			return templateUpgradeValue{}, err
		}
		merger.changes = append(merger.changes, change)
	} else if len(fields.updated) != 0 {
		change.Action, change.Fields = "update", fields.updated
		merger.changes = append(merger.changes, change)
	}
	return templateUpgradeValue{present: true, value: result}, nil
}

func templateUpgradeItemName(id string, versions ...templateUpgradeValue) string {
	for _, version := range versions {
		object, _ := version.value.(map[string]any)
		for _, field := range []string{"name", "label", "title", "prefix"} {
			if name, _ := object[field].(string); name != "" {
				return name
			}
		}
	}
	return id
}

func (merger *templateUpgradeMerger) resolve(change *ProjectTemplateUpgradeChange) (bool, error) {
	change.Action = "conflict"
	resolution, present := merger.resolutions[change.ID]
	if !present {
		return false, nil
	}
	if resolution != "project" && resolution != "template" {
		return false, invalid("invalid_template_upgrade_resolution", "冲突处理方式须为 project 或 template")
	}
	change.Resolution = resolution
	merger.resolved[change.ID] = true
	return resolution == "template", nil
}

type templateUpgradeFields struct {
	path, section string
	updated       []string
	conflicts     []string
}

func (merger *templateUpgradeMerger) mergeFields(base, local, incoming map[string]any, fieldPath string,
	fields *templateUpgradeFields) (map[string]any, error) {
	keys := make(map[string]bool)
	for _, version := range []map[string]any{base, local, incoming} {
		for key := range version {
			keys[key] = true
		}
	}
	merged := make(map[string]any, len(keys))
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		path := key
		if fieldPath != "" {
			path = fieldPath + "/" + key
		}
		value, err := merger.mergeField(templateUpgradeMember(base, key), templateUpgradeMember(local, key),
			templateUpgradeMember(incoming, key), key, path, fields)
		if err != nil {
			return nil, err
		}
		if value.present {
			merged[key] = value.value
		}
	}
	if fields.section == "automationTemplates" && fieldPath == "" {
		// Keep action and actions coupled when one side switched between single-step and multi-step.
		_, hasAction := merged["action"]
		_, hasActions := merged["actions"]
		if hasAction && hasActions {
			if merger.resolutions[fields.path] == "template" {
				if _, ok := incoming["action"]; !ok {
					delete(merged, "action")
				} else {
					delete(merged, "actions")
				}
			} else {
				if _, ok := local["action"]; !ok {
					delete(merged, "action")
				} else {
					delete(merged, "actions")
				}
				for _, field := range []string{"action", "actions"} {
					if !slices.Contains(fields.conflicts, field) {
						fields.conflicts = append(fields.conflicts, field)
					}
				}
			}
		}
	}
	return merged, nil
}

func (merger *templateUpgradeMerger) mergeField(base, local, incoming templateUpgradeValue, key, path string,
	fields *templateUpgradeFields) (templateUpgradeValue, error) {
	if reflect.DeepEqual(base, incoming) || reflect.DeepEqual(local, incoming) {
		return local, nil
	}

	if ids := templateUpgradeListIdentity(key); len(ids) != 0 {
		merged, keyed, err := merger.mergeList(fields.section, fields.path+"/"+path, ids, base, local, incoming)
		if keyed || err != nil {
			return merged, err
		}
	}
	old, oldObject := base.value.(map[string]any)
	current, currentObject := local.value.(map[string]any)
	target, targetObject := incoming.value.(map[string]any)
	if oldObject && currentObject && targetObject && key != "value" && key != "values" && key != "defaultValue" && key != "equals" {
		result, err := merger.mergeFields(old, current, target, path, fields)
		return templateUpgradeValue{value: result, present: true}, err
	}
	if reflect.DeepEqual(base, local) {
		fields.updated = append(fields.updated, path)
		return incoming, nil
	}
	fields.conflicts = append(fields.conflicts, path)
	if merger.resolutions[fields.path] == "template" {
		return incoming, nil
	}
	return local, nil
}

// Collections with a stable business identity can be merged per entry. Other
// lists, such as ordered conditions without IDs, are merged as a single field.
func templateUpgradeListIdentity(key string) []string {
	switch key {
	case "nodes", "options", "statuses", "children", "tabs", "groups", "relatedViews", "sources", "columns",
		"workflowSelectionRules", "roleDefaultRules", "crossSpaceFields", "crossProjectDateRulePresets", "generate", "items",
		"terminationReasons", "quickFilters":
		return []string{"id"}
	case "fields", "fieldBindings":
		return []string{"fieldId"}
	case "edges", "transitions":
		return []string{"from", "to"}
	default:
		return nil
	}
}
