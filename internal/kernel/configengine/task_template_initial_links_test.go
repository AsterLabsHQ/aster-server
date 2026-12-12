package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTaskTemplateInitialLinksValidation(t *testing.T) {
	newConfig := func() ProjectConfig {
		return ProjectConfig{
			Types: []Type{{ID: "asset", Key: "asset", Name: "资产"},
				{ID: "model", Key: "model", Name: "建模", IsTask: true},
				{ID: "rig", Key: "rig", Name: "绑定", IsTask: true}},
			Relations: []Relation{
				{ID: "asset_models", Name: "建模工序", ReverseName: "所属资产", SourceTypeID: "asset", TargetTypeID: "model"},
				{ID: "model_rigs", Name: "绑定工序", ReverseName: "使用模型", SourceTypeID: "model", TargetTypeID: "rig"},
			},
			TaskTemplates: []TaskTemplate{{ID: "asset-pack", Name: "资产工序", ParentTypeID: "asset", Items: []TaskTemplateItem{
				{ID: "build", Title: "建模", TypeID: "model", InitialLinks: []TaskTemplateInitialLink{
					{RelationID: "asset_models", Direction: "reverse"},
					{RelationID: "model_rigs", Direction: "forward", TargetItemID: "rigging"},
				}},
				{ID: "rigging", Title: "绑定", TypeID: "rig", DependsOn: []string{"build"}},
			}}},
		}
	}
	for _, managed := range []bool{false, true} {
		config := newConfig()
		normalized, err := normalizeConfigWithCatalog(config, nil)
		if err != nil || !reflect.DeepEqual(normalized.TaskTemplates, config.TaskTemplates) {
			t.Fatalf("parent and forward-declared sibling links should be portable (managed=%t): %v", managed, err)
		}
		encoded, err := json.Marshal(normalized.TaskTemplates)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []TaskTemplate
		if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, normalized.TaskTemplates) {
			t.Fatalf("task template did not round trip through JSON: %v", err)
		}
		if strings.Contains(string(encoded), `"targetItemId":""`) || strings.Count(string(encoded), `"initialLinks":`) != 1 {
			t.Fatalf("optional links changed the JSON shape: %s", encoded)
		}
	}
	tests := []struct {
		name   string
		change func(*ProjectConfig)
	}{
		{"unknown relation", func(config *ProjectConfig) { config.TaskTemplates[0].Items[0].InitialLinks[0].RelationID = "missing" }},
		{"unknown sibling", func(config *ProjectConfig) { config.TaskTemplates[0].Items[0].InitialLinks[1].TargetItemID = "missing" }},
		{"self reference", func(config *ProjectConfig) { config.TaskTemplates[0].Items[0].InitialLinks[1].TargetItemID = "build" }},
		{"invalid direction", func(config *ProjectConfig) { config.TaskTemplates[0].Items[0].InitialLinks[0].Direction = "unknown" }},
		{"mismatched relation endpoints", func(config *ProjectConfig) { config.TaskTemplates[0].Items[0].InitialLinks[0].Direction = "forward" }},
		{"duplicate parent link", func(config *ProjectConfig) {
			item := &config.TaskTemplates[0].Items[0]
			item.InitialLinks = append(item.InitialLinks, item.InitialLinks[0])
		}},
		{"duplicate reciprocal siblings", func(config *ProjectConfig) {
			config.TaskTemplates[0].Items[1].InitialLinks = []TaskTemplateInitialLink{
				{RelationID: "model_rigs", Direction: "reverse", TargetItemID: "build"},
			}
		}},
		{"too many links", func(config *ProjectConfig) {
			config.TaskTemplates[0].Items[0].InitialLinks = make([]TaskTemplateInitialLink, 41)
		}},
		{"removed relation", func(config *ProjectConfig) { config.Relations = config.Relations[:1] }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := newConfig()
			test.change(&config)
			_, err := normalizeConfigWithCatalog(config, nil)
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != "invalid_task_template_initial_links" {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}
