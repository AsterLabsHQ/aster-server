package definition

import (
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const (
	templatePartModules             = "modules"
	templatePartTaskTemplates       = "taskTemplates"
	templatePartSharedViews         = "sharedViews"
	templatePartAutomationTemplates = "automationTemplates"
)

func normalizeProjectTemplateParts(input *definitionbiz.CreateProjectInput) error {
	if input.TemplateParts == nil {
		return nil
	}
	if input.TemplateID == "" {
		return invalid("invalid_template_parts", "选择模板内容时须明确指定项目模板")
	}
	const partCount = 4
	if len(*input.TemplateParts) > partCount {
		return invalid("invalid_template_parts", "模板内容只能选择模块、任务模板、共享视图和自动化规则")
	}
	// Make an owned, non-nil slice so an explicitly empty list stays [] in JSON.
	parts := make([]string, len(*input.TemplateParts))
	copy(parts, *input.TemplateParts)
	slices.Sort(parts)
	for i, part := range parts {
		if i > 0 && part == parts[i-1] {
			return invalid("invalid_template_parts", "模板内容不可重复选择")
		}
		switch part {
		case templatePartModules, templatePartTaskTemplates, templatePartSharedViews, templatePartAutomationTemplates:
		default:
			return invalid("invalid_template_parts", "模板内容只能选择模块、任务模板、共享视图和自动化规则")
		}
	}
	if len(parts) == partCount {
		// An explicit selection of every section is the default request.
		input.TemplateParts = nil
	} else {
		input.TemplateParts = &parts
	}
	return nil
}

func includesProjectTemplatePart(parts *[]string, part string) bool {
	return parts == nil || slices.Contains(*parts, part)
}

func selectProjectTemplateParts(config *definitionbiz.ProjectConfig, views []ProjectTemplateSharedView, parts *[]string) []ProjectTemplateSharedView {
	if !includesProjectTemplatePart(parts, templatePartModules) {
		config.Modules = []Module{}
	}
	if !includesProjectTemplatePart(parts, templatePartTaskTemplates) {
		config.TaskTemplates = nil
	}
	if !includesProjectTemplatePart(parts, templatePartAutomationTemplates) {
		config.AutomationTemplates = nil
	}
	if !includesProjectTemplatePart(parts, templatePartSharedViews) {
		for i := range config.Modules {
			config.Modules[i].DefaultViewID = ""
		}
		return nil
	}
	return views
}
