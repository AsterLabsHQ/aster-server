package protohttp

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	contract "github.com/AsterLabsHQ/aster-server/api"
	pb "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"gopkg.in/yaml.v3"
)

// Drive the codec from the published JSON shapes, independent of the
// protobuf field walker. These are structural probes, not business fixtures.
type schemas map[string]map[string]any

func (s schemas) probe(spec map[string]any, depth, variant int, choices *int) any {
	if v, ok := spec["const"]; ok {
		return v
	}
	if values, ok := spec["enum"].([]any); ok {
		return values[0]
	}
	fields := map[string]any{}
	add := func(val any) {
		if obj, ok := val.(map[string]any); ok {
			maps.Copy(fields, obj)
		}
	}
	if ref, ok := spec["$ref"].(string); ok {
		if depth > 4 {
			return nil
		}
		val := s.probe(s[strings.TrimPrefix(ref, "#/components/schemas/")], depth+1, variant, choices)
		if spec["properties"] == nil {
			return val
		}
		add(val)
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if cases, ok := spec[key].([]any); ok {
			*choices = max(*choices, len(cases))
			return s.probe(cases[variant%len(cases)].(map[string]any), depth, variant, choices)
		}
	}
	kind := spec["type"]
	if types, ok := kind.([]any); ok {
		*choices = max(*choices, len(types))
		kind = types[variant%len(types)]
	}
	switch kind {
	case "boolean":
		return false
	case "integer":
		return int64(9007199254740993)
	case "number":
		return 1.25
	case "string":
		return "probe"
	case "null":
		return nil
	case "array":
		items, _ := spec["items"].(map[string]any)
		return []any{s.probe(items, depth, variant, choices)}
	}
	if all, ok := spec["allOf"].([]any); ok {
		for _, v := range all {
			add(s.probe(v.(map[string]any), depth, variant, choices))
		}
	}
	if additional, ok := spec["additionalProperties"].(map[string]any); ok {
		fields["key"] = s.probe(additional, depth, variant, choices)
	}
	if props, ok := spec["properties"].(map[string]any); ok {
		for key, prop := range props {
			if item, ok := prop.(map[string]any); ok {
				fields[key] = s.probe(item, depth, variant, choices)
			}
		}
	}
	return fields
}

// componentTypes lists the message type of each named document schema.
func componentTypes() map[string]pb.MessageType {
	types := map[string]pb.MessageType{}
	protoregistry.GlobalTypes.RangeMessages(func(m pb.MessageType) bool {
		d := m.Descriptor()
		if strings.HasPrefix(string(d.FullName()), "aster.") && model(d).GetComponent() {
			types[string(d.Name())] = m
		}
		return true
	})
	return types
}

func TestComponentProjections(t *testing.T) {
	var doc struct{ Components struct{ Schemas schemas } }
	if err := yaml.Unmarshal(contract.OpenAPI(), &doc); err != nil {
		t.Fatal(err)
	}
	types := componentTypes()
	// JSON Schema predicates only constrain other objects and carry no data.
	for _, name := range []string{
		"AutomationMetricDigestRuleShape", "AutomationNodeNotificationTrigger",
		"AutomationNotificationTriggerAllowed", "AutomationCollectionConditionsRequired",
		"MemberWorkItemNotificationActions", "CompoundFieldMetadataRule", "FormulaFieldMetadataRule",
		"AutomationStoredConditions", "StoredDefinitionDefaults", "StoredProjectNodeFlow",
	} {
		if doc.Components.Schemas[name] == nil {
			t.Fatalf("missing constraint %s", name)
		}
		delete(doc.Components.Schemas, name)
	}
	if len(types) != len(doc.Components.Schemas) {
		t.Fatalf("got %d types for %d data schemas", len(types), len(doc.Components.Schemas))
	}
	checked := 0
	for name, spec := range doc.Components.Schemas {
		m := types[name]
		if m == nil {
			t.Errorf("no generated message for %s", name)
			continue
		}
		// Exercise variant branches as well as nullable fields.
		seen := map[string]bool{}
		choices := 1
		for choice := 0; choice < choices; choice++ {
			raw, err := json.Marshal(doc.Components.Schemas.probe(spec, 0, choice, &choices))
			if err != nil {
				t.Fatal(err)
			}
			if seen[string(raw)] {
				continue
			}
			seen[string(raw)] = true
			checked++
			p, err := bindJSON(m.New(), raw)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			checkLeaves(t, p.root, name)
			out, err := p.bytes()
			if err != nil || !bytes.Equal(raw, out) {
				t.Errorf("shape changed for %s (%v)", name, err)
			}
		}
	}
	t.Logf("checked %d payloads across %d data components", checked, len(types))
}
