package store

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
)

type ProjectTemplateUpgradeConflictKey struct {
	Section string `json:"section"`
	ID      string `json:"id"`
}

type ProjectTemplateUpgradeChange struct {
	Section    string   `json:"section"`
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Action     string   `json:"action"`
	Resolution string   `json:"resolution,omitempty"`
	Fields     []string `json:"fields"`
}

type projectTemplateMergeValue struct {
	present bool
	data    any
}

func mergeProjectTemplateSection[T any](section string, base, local, incoming []T, id func(T) string, name func(T) string, resolutions map[ProjectTemplateUpgradeConflictKey]string) ([]T, []ProjectTemplateUpgradeChange, error) {
	originals, current, proposed := indexBy(base, id), indexBy(local, id), indexBy(incoming, id)
	order := make([]string, 0, len(local)+len(incoming))
	seen := make(map[string]bool)
	for _, entries := range [][]T{local, incoming, base} {
		for _, item := range entries {
			key := id(item)
			if !seen[key] {
				order = append(order, key)
				seen[key] = true
			}
		}
	}
	merged := make([]T, 0, len(local))
	changes := make([]ProjectTemplateUpgradeChange, 0)
	for _, key := range order {
		old, err := readProjectTemplateMergeValue(originals, key)
		if err != nil {
			return nil, nil, err
		}
		project, err := readProjectTemplateMergeValue(current, key)
		if err != nil {
			return nil, nil, err
		}
		template, err := readProjectTemplateMergeValue(proposed, key)
		if err != nil {
			return nil, nil, err
		}
		resolution := resolutions[ProjectTemplateUpgradeConflictKey{Section: section, ID: key}]
		fields := []string{}
		result := mergeProjectTemplateValue(old, project, template, "", resolution, &fields)
		var label string
		if result.present {
			body, err := json.Marshal(result.data)
			if err != nil {
				return nil, nil, err
			}
			var item T
			if err := json.Unmarshal(body, &item); err != nil {
				return nil, nil, err
			}
			merged = append(merged, item)
			label = name(item)
		} else {
			for _, versions := range []map[string]T{current, proposed, originals} {
				if item, present := versions[key]; present {
					label = name(item)
					break
				}
			}
		}
		action := projectTemplateUpgradeAction(project, template, result, fields)
		if action == "" {
			continue
		}
		change := ProjectTemplateUpgradeChange{Section: section, ID: key, Name: label, Action: action, Fields: fields}
		if action == "conflict" {
			change.Resolution = resolution
		}
		changes = append(changes, change)
	}
	if section == "modules" {
		if orderChange := mergeProjectTemplateModuleOrder(base, local, incoming, merged, id, seen, resolutions); orderChange != nil {
			changes = append(changes, *orderChange)
		}
	}
	return merged, changes, nil
}

func mergeProjectTemplateModuleOrder[T any](base, local, incoming, merged []T, id func(T) string, seen map[string]bool, resolutions map[ProjectTemplateUpgradeConflictKey]string) *ProjectTemplateUpgradeChange {
	active := indexBy(merged, id)
	presence := make(map[string]int, len(active))
	for _, entries := range [][]T{base, local, incoming} {
		for _, item := range entries {
			key := id(item)
			if _, survives := active[key]; survives {
				presence[key]++
			}
		}
	}
	projected := func(entries []T) []string {
		order := make([]string, 0, len(entries))
		for _, item := range entries {
			if key := id(item); presence[key] == 3 {
				order = append(order, key)
			}
		}
		return order
	}
	oldOrder, localOrder, templateOrder := projected(base), projected(local), projected(incoming)
	if slices.Equal(localOrder, templateOrder) {
		return nil
	}
	key := "__template_order__"
	for sequence := 1; seen[key]; sequence++ {
		key = "__template_order__" + strconv.Itoa(sequence)
	}
	change := ProjectTemplateUpgradeChange{Section: "modules", ID: key, Name: "模块顺序", Fields: []string{"order"}}
	switch {
	case slices.Equal(oldOrder, templateOrder):
		change.Action = "preserve"
	case slices.Equal(oldOrder, localOrder):
		change.Action = "update"
	default:
		change.Action = "conflict"
		change.Resolution = resolutions[ProjectTemplateUpgradeConflictKey{Section: "modules", ID: key}]
	}
	if change.Action == "update" || change.Resolution == "template" {
		cursor := 0
		for i, item := range merged {
			if presence[id(item)] == 3 {
				merged[i] = active[templateOrder[cursor]]
				cursor++
			}
		}
	}
	return &change
}

func readProjectTemplateMergeValue[T any](values map[string]T, key string) (projectTemplateMergeValue, error) {
	item, present := values[key]
	if !present {
		return projectTemplateMergeValue{}, nil
	}
	body, err := json.Marshal(item)
	if err != nil {
		return projectTemplateMergeValue{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	value := projectTemplateMergeValue{present: true}
	if err := decoder.Decode(&value.data); err != nil {
		return projectTemplateMergeValue{}, err
	}
	return value, nil
}

// Maps merge recursively while arrays remain ordered, indivisible values.
func mergeProjectTemplateValue(base, local, incoming projectTemplateMergeValue, path, resolution string, fields *[]string) projectTemplateMergeValue {
	switch {
	case reflect.DeepEqual(local, incoming), reflect.DeepEqual(base, incoming):
		return local
	case reflect.DeepEqual(base, local):
		return incoming
	}
	oldObject, oldIsObject := base.data.(map[string]any)
	localObject, localIsObject := local.data.(map[string]any)
	newObject, newIsObject := incoming.data.(map[string]any)
	if localIsObject && newIsObject && (oldIsObject || (!base.present && path != "")) {
		keys := make(map[string]bool, len(localObject)+len(newObject))
		for _, object := range []map[string]any{oldObject, localObject, newObject} {
			for key := range object {
				keys[key] = true
			}
		}
		order := make([]string, 0, len(keys))
		for key := range keys {
			order = append(order, key)
		}
		slices.Sort(order)
		merged := make(map[string]any, len(keys))
		for _, key := range order {
			oldValue, oldPresent := oldObject[key]
			localValue, localPresent := localObject[key]
			newValue, newPresent := newObject[key]
			fieldPath := key
			if path != "" {
				fieldPath = path + "." + key
			}
			field := mergeProjectTemplateValue(
				projectTemplateMergeValue{present: oldPresent, data: oldValue},
				projectTemplateMergeValue{present: localPresent, data: localValue},
				projectTemplateMergeValue{present: newPresent, data: newValue},
				fieldPath, resolution, fields)
			if field.present {
				merged[key] = field.data
			}
		}
		return projectTemplateMergeValue{present: true, data: merged}
	}
	if path == "" {
		path = "$"
	}
	*fields = append(*fields, path)
	if resolution == "template" {
		return incoming
	}
	return local
}

func projectTemplateUpgradeAction(local, incoming, merged projectTemplateMergeValue, fields []string) string {
	switch {
	case len(fields) > 0:
		return "conflict"
	case reflect.DeepEqual(local, merged):
		if !reflect.DeepEqual(local, incoming) {
			return "preserve"
		}
		return ""
	case !local.present:
		return "add"
	case !merged.present:
		return "remove"
	default:
		return "update"
	}
}
