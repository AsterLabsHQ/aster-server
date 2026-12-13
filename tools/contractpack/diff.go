package contractpack

import (
	"cmp"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Change describes one difference relative to the previous master artifact.
type Change struct {
	Category    string  `json:"category"`
	Kind        string  `json:"kind"`
	Path        string  `json:"path"`
	OperationID *string `json:"operationId,omitempty"`
	Detail      string  `json:"detail"`
}

type report struct {
	SchemaVersion int      `json:"schemaVersion"`
	Base          *string  `json:"base"`
	Breaking      []Change `json:"breaking"`
	Changes       []Change `json:"changes"`
}

func compareChange(a, b Change) int {
	// More than one HTTP rule violation may have the same three sort keys.
	if n := cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(a.Path, b.Path),
		cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Detail, b.Detail)); n != 0 {
		return n
	}
	if a.OperationID != nil && b.OperationID != nil {
		return cmp.Compare(*a.OperationID, *b.OperationID)
	}
	return 0
}

func (c Change) valid() bool {
	if strings.TrimSpace(c.Path) == "" || strings.TrimSpace(c.Detail) == "" || (c.Category == "http") != (c.OperationID != nil) {
		return false
	}
	switch c.Category {
	case "http":
		return strings.TrimSpace(c.Kind) != ""
	case "event":
		return c.Kind == "added" || c.Kind == "removed" || c.Kind == "schema-breaking" || c.Kind == "schema-changed"
	case "permission":
		return c.Kind == "added" || c.Kind == "removed"
	}
	return false
}

func (c Change) breakingKind() bool {
	return c.Kind == "removed" || c.Kind == "schema-breaking" || c.Kind == closedResponsePropertyAdded
}

func (r report) validate(previous *string) error {
	if r.SchemaVersion != 1 || !reflect.DeepEqual(r.Base, previous) || r.Changes == nil || r.Breaking == nil ||
		(previous == nil && len(r.Changes) != 0) || !slices.IsSortedFunc(r.Changes, compareChange) || !slices.IsSortedFunc(r.Breaking, compareChange) {
		return errors.New("invalid diff.json metadata or change order")
	}
	// Both lists are sorted. Consume each breaking entry once, including
	// repeated HTTP findings whose severity is known only to oasdiff.
	pending := r.Breaking
	for _, c := range r.Changes {
		if !c.valid() {
			return errors.New("invalid diff.json change")
		}
		breaking := len(pending) > 0 && reflect.DeepEqual(c, pending[0])
		if (c.Category != "http" || c.Kind == closedResponsePropertyAdded) && c.breakingKind() != breaking {
			return errors.New("incorrect change classification in diff.json")
		}
		if breaking {
			pending = pending[1:]
		}
	}
	if len(pending) != 0 {
		return errors.New("breaking change missing from changes")
	}
	return nil
}

func (r *report) add(category, path, kind, detail string) {
	c := Change{Category: category, Path: path, Kind: kind, Detail: detail}
	if category == "http" {
		c.OperationID = new(string) // A resolved document location can span operations.
	}
	r.Changes = append(r.Changes, c)
	if c.breakingKind() {
		r.Breaking = append(r.Breaking, c)
	}
}

func (r *report) compareCatalogs(base baseline, permissions []string, events []Event) {
	for _, id := range base.permissions {
		if _, found := slices.BinarySearch(permissions, id); !found {
			r.add("permission", id, "removed", "删除权限")
		}
	}
	for _, id := range permissions {
		if _, found := slices.BinarySearch(base.permissions, id); !found {
			r.add("permission", id, "added", "新增权限")
		}
	}
	old := make(map[string]Event, len(base.catalog.Events))
	for _, e := range base.catalog.Events {
		old[e.Name] = e
	}
	for _, e := range events {
		prev, found := old[e.Name]
		delete(old, e.Name)
		switch {
		case !found:
			r.add("event", e.Name, "added", "新增事件")
		case prev.SchemaVersion != e.SchemaVersion:
			r.add("event", e.Name, "schema-breaking", "事件版本变化")
		case prev.RequiredScope != e.RequiredScope:
			r.add("event", e.Name, "schema-breaking", "订阅所需权限变化")
		case !reflect.DeepEqual(prev.DataSchema, e.DataSchema):
			if additiveSchema(prev.DataSchema, e.DataSchema) {
				r.add("event", e.Name, "schema-changed", "新增可选字段或更新说明")
			} else {
				r.add("event", e.Name, "schema-breaking", "事件字段或约束变化")
			}
		}
	}
	for name := range old {
		r.add("event", name, "removed", "删除事件")
	}
}

// Compare normalized EventCatalog schemas. Only descriptions and additions
// of optional properties can change without a breaking report.
func additiveSchema(old, current map[string]any) bool {
	constraints := func(schema map[string]any) map[string]any {
		result := maps.Clone(schema)
		for _, key := range []string{"properties", "items", "description"} {
			delete(result, key)
		}
		return result
	}
	if !reflect.DeepEqual(constraints(old), constraints(current)) {
		return false
	}
	if !additiveChild(old["items"], current["items"]) {
		return false
	}
	before, _ := old["properties"].(map[string]any)
	after, _ := current["properties"].(map[string]any)
	for name, value := range before {
		next, exists := after[name]
		if !exists || !additiveChild(value, next) {
			return false
		}
	}
	return true
}

func additiveChild(old, current any) bool {
	if reflect.DeepEqual(old, current) {
		return true
	}
	from, fromObject := old.(map[string]any)
	to, toObject := current.(map[string]any)
	return fromObject && toObject && additiveSchema(from, to)
}
