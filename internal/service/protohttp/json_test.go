package protohttp

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"

	business "github.com/AsterLabsHQ/aster-proto/business/common/v1"
	workitem "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	common "github.com/AsterLabsHQ/aster-proto/common/v1"
	contract "github.com/AsterLabsHQ/aster-server/api"
)

func TestBodyUsesGeneratedFields(t *testing.T) {
	in := &workitem.CreateRecord{}
	p, err := bindJSON(in.ProtoReflect(), []byte(`{"typeId":"bug","title":"before","expectedConfigRevision":9007199254740993,"skipBusinessLineDefault":false,"values":{"checks":false,"score":1.00000000000000000001,"tags":[],"items":[{"approved":true}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.GetExpectedConfigRevision() != 9007199254740993 || in.SkipBusinessLineDefault == nil || in.GetSkipBusinessLineDefault() || in.BusinessLineId != nil {
		t.Fatal("lost field presence or precision")
	}
	values := in.GetValues()
	if values["checks"].GetFieldValue().GetScalarFieldValue() == nil || values["tags"].GetFieldValue().GetScalarFieldValue().GetArray() == nil || len(values["items"].GetFieldValue().GetCompoundFieldValue().GetValue()) != 1 {
		t.Fatal("missing typed oneof variants")
	}
	in.Title = proto.String("edited")
	values["checks"].GetFieldValue().GetScalarFieldValue().Variant = &common.ScalarFieldValue_Boolean{Boolean: true}
	out, err := p.bytes()
	if err != nil || !bytes.Contains(out, []byte(`"title":"edited"`)) || !bytes.Contains(out, []byte(`"checks":true`)) || !bytes.Contains(out, []byte(`"score":1.00000000000000000001`)) || !bytes.Contains(out, []byte(`"tags":[]`)) {
		t.Fatalf("bad projection %s (%v)", out, err)
	}
}

func TestNullEmptyAndZero(t *testing.T) {
	for _, raw := range []string{`{}`, `{"items":[]}`, `{"items":null}`, `{"items":[{"body":"","revision":0,"authorMemberId":null}]}`} {
		m := &workitem.RecordCommentPage{}
		p, err := bindJSON(m.ProtoReflect(), []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		out, err := p.bytes()
		if err != nil || string(out) != raw {
			t.Fatalf("%s => %s, %v", raw, out, err)
		}
		if len(m.Items) > 0 && (m.Items[0].Revision == nil || m.Items[0].Body == nil || m.Items[0].AuthorMemberId != nil) {
			t.Fatal("presence lost")
		}
	}
}

func checkLeaves(t *testing.T, n *node, path string) {
	t.Helper()
	if _, ok := n.token.(json.Delim); !ok && n.token != nil && n.read == nil {
		t.Errorf("unbound example field %s", path)
	}
	for _, child := range n.children {
		checkLeaves(t, child, path+"."+child.name)
	}
}

func TestDocumentExamplesBindToMessages(t *testing.T) {
	var doc struct{ Paths map[string]map[string]any }
	if err := yaml.Unmarshal(contract.OpenAPI(), &doc); err != nil {
		t.Fatal(err)
	}
	types := componentTypes()
	checked := make(map[string]bool)
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				walk(child)
			}
		case map[string]any:
			for _, child := range v {
				walk(child)
			}
			if example, ok := v["example"].(map[string]any); ok {
				schema, _ := v["schema"].(map[string]any)
				if all, ok := schema["allOf"].([]any); ok && len(all) > 0 {
					// Properties that the response adds inline have no field in the message.
					properties, _ := schema["properties"].(map[string]any)
					example = maps.Clone(example)
					for name := range properties {
						delete(example, name)
					}
					schema, _ = all[0].(map[string]any)
				}
				ref, ok := schema["$ref"].(string)
				if !ok {
					return // An inline body has no message of its own.
				}
				name := strings.TrimPrefix(ref, "#/components/schemas/")
				kind := types[name]
				if kind == nil {
					t.Fatalf("missing example type %s", name)
				}
				raw, err := json.Marshal(example)
				if err != nil {
					t.Fatal(err)
				}
				p, err := bindJSON(kind.New(), raw)
				if err != nil {
					t.Fatal(err)
				}
				checkLeaves(t, p.root, name)
				out, err := p.bytes()
				if err != nil || !bytes.Equal(out, raw) {
					t.Fatalf("changed %s example: %s", name, out)
				}
				checked[name] = true
			}
		}
	}
	for _, methods := range doc.Paths {
		walk(methods)
	}
	for _, name := range []string{"TenantProfile", "GlobalSearchInput", "CrossProjectRecordQueryInput"} {
		if !checked[name] {
			t.Errorf("missing document example for %s", name)
		}
	}
}

func TestBindRejectsCatalogDrift(t *testing.T) {
	c, err := registrations()
	if err != nil {
		t.Fatal(err)
	}
	var policies []Policy
	for _, ep := range c {
		policies = append(policies, Policy{ep.Method, ep.Path, ep.Owner, func(kratos.Context) error { return nil }})
	}
	if _, err := Bind(policies); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(policies[1:]); err == nil {
		t.Error("missing policy accepted")
	}
	if _, err := Bind(append(policies, policies[0])); err == nil {
		t.Error("duplicate policy accepted")
	}
	policies[0].Owner = "foreign"
	if _, err := Bind(policies); err == nil {
		t.Error("wrong owner accepted")
	}
}

func TestRepeatedAndInvalidParameters(t *testing.T) {
	raw := map[string][]string{"typeId": {"alpha", "beta"}, "limit": {"01"}, "cursor": {"a", "b"}}
	m := &workitem.ListRecordsRequest{}
	bindParameters(m.ProtoReflect(), raw, nil)
	if m.Limit != nil || m.Cursor != nil || len(m.GetTypeId()) != 2 {
		t.Fatal("malformed or repeated query normalized")
	}
	query := map[string][]string{"limit": {"01"}, "cursor": {"a", "b"}}
	projectParameters(m.ProtoReflect(), nil, query)
	if !reflect.DeepEqual(query, raw) {
		t.Fatalf("unexpected query %v", query)
	}
}

func TestComposedMapAndSentinel(t *testing.T) {
	input := &workitem.CreateRecordTaskTemplate{}
	p, err := bindJSON(input.ProtoReflect(), []byte(`{"expectedTemplateId":"","itemValues":{"row":{"flag":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := input.GetExpectedTemplateId().GetVariant().(*workitem.CreateRecordTaskTemplate_ExpectedTemplateIdValue_Case2); !ok {
		t.Fatal("empty sentinel treated as an identifier")
	}
	flag := input.GetItemValues().GetValue()["row"].GetValues().GetValue()["flag"].GetScalarFieldValue()
	if flag == nil {
		t.Fatal("nested map missing")
	}
	flag.Variant = &common.ScalarFieldValue_Boolean{Boolean: true}
	raw, err := p.bytes()
	if err != nil || string(raw) != `{"expectedTemplateId":"","itemValues":{"row":{"flag":true}}}` {
		t.Fatalf("map projection: %s, %v", raw, err)
	}
}

func TestConditionalHistoryAndFilters(t *testing.T) {
	history := &workitem.RecordHistoryPage{}
	raw := []byte(`{"items":[{"changes":[{"before":null,"after":"new","field":"title"},{"field":"node_review_opinion","before":null,"after":{"conclusionId":"a","comment":"approved"}}]}]}`)
	p, err := bindJSON(history.ProtoReflect(), raw)
	if err != nil {
		t.Fatal(err)
	}
	checkLeaves(t, p.root, "history")
	changes := history.GetItems()[0].GetChanges()
	if changes[0].GetBefore().GetValue() == nil || changes[0].GetAfter().GetValue().GetFieldValue().GetScalarFieldValue() == nil ||
		changes[1].GetBefore().GetReview() == nil || changes[1].GetAfter().GetReview().GetComment() != "approved" {
		t.Fatal("history discriminator ignored")
	}
	out, err := p.bytes()
	if err != nil || !bytes.Equal(raw, out) {
		t.Fatalf("changed history: %s (%v)", out, err)
	}

	filter := &business.ProjectDetailRelatedViewCrossSpaceFilter{}
	raw = []byte(`{"all":[{"fieldKey":"a","fieldKind":"boolean","operator":"eq","value":true},{"fieldKey":"b","fieldKind":"text","operator":"eq","anchorFieldId":"ref"}]}`)
	p, err = bindJSON(filter.ProtoReflect(), raw)
	if err != nil {
		t.Fatal(err)
	}
	checkLeaves(t, p.root, "filter")
	cases := filter.GetAll().GetAll()
	if !cases[0].GetCrossSpaceRelatedViewFilter().GetValue().GetBoolean() || cases[1].GetFieldKey().GetAnchorFieldId() != "ref" {
		t.Fatal("literal and anchor filters conflated")
	}
}
