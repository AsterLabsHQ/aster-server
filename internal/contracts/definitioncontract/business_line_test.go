package definitioncontract

import (
	"errors"
	"ones.local/backend/internal/platform/errs"
	"slices"
	"strconv"
	"testing"
)

func TestBusinessLineTreeProjectsStableOrderAndActivity(t *testing.T) {
	definitions := []BusinessLineDefinition{
		{ID: "test", ParentID: "studio", Name: "  审核  ", Position: 3, Active: true},
		{ID: "tools", Name: "制作工具", Position: 2, Active: true},
		{ID: "studio", Name: "内容制作", Position: 1, Active: false},
		{ID: "verify", ParentID: "test", Name: "验收", Active: true},
		{ID: "other", ParentID: "studio", Name: "其他", Position: 3, Active: false},
	}
	items, err := ProjectBusinessLineTree(definitions)
	if err != nil {
		t.Fatal(err)
	}
	var order, eligible []string
	for _, item := range items {
		order = append(order, item.ID)
		if item.EffectiveActive {
			eligible = append(eligible, item.ID)
		}
	}
	if !slices.Equal(order, []string{"studio", "other", "test", "verify", "tools"}) || !slices.Equal(eligible, []string{"tools"}) {
		t.Fatalf("unexpected scope order or availability: %+v", items)
	}
	if !items[2].Active || items[2].Name != "审核" || definitions[0].Name != "  审核  " {
		t.Fatal("ancestor availability or normalization changed a stored definition")
	}
	definitions[2].Active = true
	items, err = ProjectBusinessLineTree(definitions)
	if err != nil {
		t.Fatal(err)
	}
	if items[1].EffectiveActive || !items[2].EffectiveActive || !items[3].EffectiveActive {
		t.Fatalf("reactivating the parent must restore only individually active descendants: %+v", items)
	}
}

func TestBusinessLineTreeProjectsOptionalSharedRoutingKeys(t *testing.T) {
	items, err := ProjectBusinessLineTree([]BusinessLineDefinition{
		{ID: "engineering", Name: "研发", Active: true, RoutingKey: "release.v2"},
		{ID: "web", Name: "网页", ParentID: "engineering", Active: true},
		{ID: "mobile", Name: "移动端", ParentID: "engineering", Active: true, RoutingKey: "release.v2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{items[0].RoutingKey, items[1].RoutingKey, items[2].RoutingKey}
	if !slices.Equal(got, []string{"release.v2", "release.v2", ""}) {
		t.Fatalf("routing keys must be optional, shareable and local to their selected line: %v", got)
	}
}

func TestBusinessLineTreeRejectsInvalidTopology(t *testing.T) {
	for name, definitions := range map[string][]BusinessLineDefinition{
		"missing parent":  {{ID: "design", Name: "Design", ParentID: "unknown"}},
		"self cycle":      {{ID: "design", Name: "Design", ParentID: "design"}},
		"mutual cycle":    {{ID: "design", Name: "Design", ParentID: "build"}, {ID: "build", Name: "Build", ParentID: "design"}},
		"duplicate":       {{ID: "design", Name: "Design"}, {ID: "design", Name: "Build"}},
		"invalid ID":      {{ID: "team/design", Name: "Design"}},
		"invalid routing": {{ID: "design", Name: "Design", RoutingKey: "team/design"}},
		"no title":        {{ID: "design", Name: "  "}},
		"bad position":    {{ID: "design", Name: "Design", Position: -1}},
		"too many items":  make([]BusinessLineDefinition, maxBusinessLines+1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ProjectBusinessLineTree(definitions)
			assertInvalidBusinessLineTree(t, err)
		})
	}
	var parent string
	definitions := make([]BusinessLineDefinition, 0, MaxBusinessLineDepth+1)
	for i := range MaxBusinessLineDepth + 1 {
		id := "level-" + strconv.Itoa(i)
		definitions = append(definitions, BusinessLineDefinition{ID: id, Name: id, ParentID: parent, Active: true})
		parent = id
	}
	if items, err := ProjectBusinessLineTree(definitions[:MaxBusinessLineDepth]); err != nil || len(items) != MaxBusinessLineDepth {
		t.Fatalf("maximum configured depth rejected: %+v, %v", items, err)
	}
	_, err := ProjectBusinessLineTree(definitions)
	assertInvalidBusinessLineTree(t, err)
}

func assertInvalidBusinessLineTree(t *testing.T, err error) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "invalid_business_line_directory" {
		t.Fatalf("expected invalid business line directory, got %v", err)
	}
}
