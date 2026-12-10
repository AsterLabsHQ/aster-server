package configengine

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func projectDetailLayoutTestConfiguration() ProjectDefinition {
	config := projectFormTestConfiguration()
	form := &config.Forms[1]
	form.Fields = append(form.Fields, ProjectFormField{FieldID: "evidence"}, ProjectFormField{FieldID: "approved"}, ProjectFormField{FieldID: "priority"})
	form.DetailLayout = &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{
		{ID: "review", Name: " 审核 ", Groups: []ProjectDetailLayoutGroup{
			{ID: "evidence", Name: " 凭证 ", FieldIDs: []string{"approved", "evidence"}},
			{ID: "priority", Name: "优先级", FieldIDs: []string{"priority"}},
		}},
		{ID: "notes", Name: "备注", Groups: []ProjectDetailLayoutGroup{
			{ID: "evidence", Name: "反馈", FieldIDs: []string{"notes"}},
		}},
	}}
	return config
}

func TestProjectDetailLayoutConfiguration(t *testing.T) {
	config := projectDetailLayoutTestConfiguration()
	input := config.Forms[1].DetailLayout
	if err := normalizeProjectDefinition(&config); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(config); err != nil {
		t.Fatal(err)
	}
	form := config.Forms[1]
	tabs := form.DetailLayout.Tabs
	if tabs[0].ID != "review" || tabs[1].ID != "notes" || tabs[0].Name != "审核" ||
		tabs[0].Groups[0].ID != "evidence" || tabs[0].Groups[1].ID != "priority" || tabs[0].Groups[0].Name != "凭证" ||
		!slices.Equal(tabs[0].Groups[0].FieldIDs, []string{"approved", "evidence"}) {
		t.Fatalf("layout order or title normalization changed: %+v", tabs)
	}
	for i, fieldID := range []string{"notes", "evidence", "approved", "priority"} {
		if form.Fields[i].FieldID != fieldID {
			t.Fatalf("presentation order changed the canonical form fields: %+v", form.Fields)
		}
	}
	tabs[0].Groups[0].FieldIDs[0] = "changed"
	if input.Tabs[0].Name != " 审核 " || input.Tabs[0].Groups[0].Name != " 凭证 " || input.Tabs[0].Groups[0].FieldIDs[0] != "approved" {
		t.Fatal("normalization modified or aliased the supplied layout")
	}
	if config.Forms[2].DetailLayout != nil {
		t.Fatal("legacy detail form acquired a layout")
	}
}

func TestInvalidProjectDetailLayoutConfiguration(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*ProjectForm)
	}{
		{"create context", func(form *ProjectForm) { form.Context = "create" }},
		{"transition context", func(form *ProjectForm) { form.Context = "transition" }},
		{"empty layout", func(form *ProjectForm) { form.DetailLayout.Tabs = nil }},
		{"too many tabs", func(form *ProjectForm) { form.DetailLayout.Tabs = slices.Repeat(form.DetailLayout.Tabs, 7) }},
		{"invalid tab id", func(form *ProjectForm) { form.DetailLayout.Tabs[1].ID = "invalid id" }},
		{"duplicate tab", func(form *ProjectForm) { form.DetailLayout.Tabs[1].ID = form.DetailLayout.Tabs[0].ID }},
		{"blank tab title", func(form *ProjectForm) { form.DetailLayout.Tabs[1].Name = "  " }},
		{"empty tab", func(form *ProjectForm) { form.DetailLayout.Tabs[1].Groups = nil }},
		{"too many groups", func(form *ProjectForm) {
			tab := &form.DetailLayout.Tabs[0]
			tab.Groups = slices.Repeat(tab.Groups, 13)
		}},
		{"duplicate group", func(form *ProjectForm) {
			groups := form.DetailLayout.Tabs[0].Groups
			groups[1].ID = groups[0].ID
		}},
		{"long group title", func(form *ProjectForm) { form.DetailLayout.Tabs[0].Groups[0].Name = strings.Repeat("字", 121) }},
		{"empty group", func(form *ProjectForm) { form.DetailLayout.Tabs[0].Groups[0].FieldIDs = nil }},
		{"too many fields", func(form *ProjectForm) {
			group := &form.DetailLayout.Tabs[0].Groups[0]
			group.FieldIDs = slices.Repeat(group.FieldIDs, 41)
		}},
		{"field outside this form", func(form *ProjectForm) { form.DetailLayout.Tabs[0].Groups[0].FieldIDs[0] = "unbound" }},
		{"field repeated across tabs", func(form *ProjectForm) { form.DetailLayout.Tabs[1].Groups[0].FieldIDs[0] = "approved" }},
		{"omitted field", func(form *ProjectForm) { form.DetailLayout.Tabs[0].Groups[0].FieldIDs = []string{"approved"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := projectDetailLayoutTestConfiguration()
			test.change(&config.Forms[1])
			err := normalizeProjectDefinition(&config)
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_project_detail_layout" {
				t.Fatalf("expected invalid_project_detail_layout, got %v", err)
			}
		})
	}
}
