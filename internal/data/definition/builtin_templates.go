package definition

import (
	"embed"
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

// Built-in templates are stored in the same snapshot format as custom template versions: each
// carries its own definition plus project content, and a project copies it once.
//
//go:embed builtin_templates/*.json
var builtinTemplateSnapshots embed.FS

type builtinProjectTemplate struct {
	id, name, description string
}

var builtinProjectTemplates = []builtinProjectTemplate{
	{id: "blank", name: "空白项目", description: "从空白开始，定义自己的类型、字段、关系和流程"},
	{id: "software", name: "软件研发", description: "迭代、需求、缺陷及研发任务，包含评审、验证和重开路径"},
	{id: "content", name: "内容制作", description: "镜头、资产和制作任务，包含角色与道具关联"},
}

func builtinTemplates() []definitionbiz.Template {
	templates := make([]definitionbiz.Template, len(builtinProjectTemplates))
	for i, definition := range builtinProjectTemplates {
		templates[i] = definition.metadata()
	}
	return templates
}

func findBuiltinProjectTemplate(id string) (builtinProjectTemplate, bool) {
	index := slices.IndexFunc(builtinProjectTemplates, func(template builtinProjectTemplate) bool { return template.id == id })
	if index < 0 {
		return builtinProjectTemplate{}, false
	}
	return builtinProjectTemplates[index], true
}

func (template builtinProjectTemplate) metadata() definitionbiz.Template {
	return definitionbiz.Template{
		ID:                  template.id,
		Name:                template.name,
		Description:         template.description,
		Revision:            1,
		SampleDataAvailable: configengine.TemplateOffersSamples(template.id),
	}
}

func (template builtinProjectTemplate) contents() (projectTemplateContents, error) {
	raw, err := builtinTemplateSnapshots.ReadFile("builtin_templates/" + template.id + ".json")
	if err != nil {
		return projectTemplateContents{}, err
	}
	contents, err := decodeProjectTemplateSnapshot(raw)
	if err != nil {
		return projectTemplateContents{}, err
	}
	contents.definition.InitializeLists()
	return contents, nil
}
