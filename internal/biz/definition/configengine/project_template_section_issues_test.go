package configengine

import (
	"errors"
	"reflect"
	"testing"
)

func TestCollectProjectTemplateSectionIssues(t *testing.T) {
	release := &ProjectDefinition{Types: []ProjectWorkItemType{
		{ID: "parent", Key: "parent", Name: "父工作项"},
		{ID: "child", Key: "child", Name: "工序", IsTask: true},
	}}
	config := materializeProjectDefinition(*release)
	config.Modules = []Module{
		{ID: "orphan", Name: "缺少类型", TypeID: "missing", DefaultViewID: "also-missing"},
		{ID: "cascade", Name: "引用待修视图", TypeID: "parent", DefaultViewID: "bad-view"},
		{ID: "missing-view", Name: "缺少默认视图", TypeID: "parent", DefaultViewID: "not-created"},
	}
	config.TaskTemplates = []TaskTemplate{
		{ID: "pack", Name: "工序包", ParentTypeID: "parent", Items: []TaskTemplateItem{
			{ID: "bad-type", Title: "缺少类型工序", TypeID: "missing"},
			{ID: "bad-role", Title: " 缺少角色工序 ", TypeID: "child", AssigneeRoleID: "missing"},
		}},
		{ID: "pack-links", Name: "关联工序包", ParentTypeID: "parent", Items: []TaskTemplateItem{
			{ID: "bad-link", Title: "缺少关系工序", TypeID: "child", InitialLinks: []TaskTemplateInitialLink{{RelationID: "missing", Direction: "forward"}}},
		}},
	}
	config.AutomationTemplates = []AutomationTemplate{{ID: "preset", Name: "缺少触发类型的自动化",
		Trigger: AutomationTrigger{EventType: "work_item.created", TypeID: "missing"}, ConditionMatch: "all",
		Actions: []AutomationAction{{Kind: "create_record", TypeID: "parent", Title: "生成工作项"}}}}
	contents := projectTemplateContents{config: config, definition: (*release), views: []ProjectTemplateSharedView{
		{SourceID: "bad-view", ViewInput: ViewInput{Name: "无效视图模式", TypeID: "parent", Mode: "grid", Visibility: "shared"}},
	}}
	type expectation struct {
		section string
		id      string
		item    string
		code    string
	}
	var actual []expectation
	if err := collectProjectTemplateSectionIssues(t.Context(), nil, "unused", "", contents, func(err error, location TemplatePublicationLocation) {
		var issue *Error
		if !errors.As(err, &issue) || issue.Message == "" || location.Name == "" {
			t.Fatalf("unusable diagnostic: %v at %+v", err, location)
		}
		actual = append(actual, expectation{location.Section, location.ID, location.ItemID, issue.Code})
	}); err != nil {
		t.Fatal(err)
	}
	if expected := []expectation{
		{"sharedViews", "bad-view", "", "invalid_view_mode"},
		{"modules", "orphan", "", "invalid_module"},
		{"modules", "missing-view", "", "invalid_module_default_view"},
		{"taskTemplates", "pack", "bad-type", "invalid_task_template_item"},
		{"taskTemplates", "pack", "bad-role", "invalid_task_template_assignee_role"},
		{"taskTemplates", "pack-links", "bad-link", "invalid_task_template_initial_links"},
		{"automationTemplates", "preset", "", "invalid_automation_definition"},
	}; !reflect.DeepEqual(actual, expected) {
		t.Fatalf("independent blockers or their locations were lost: got %+v, want %+v", actual, expected)
	}
	if got := config.TaskTemplates[0].Items[1].Title; got != " 缺少角色工序 " {
		t.Fatalf("preflight normalized the saved task item in place: %q", got)
	}
}
