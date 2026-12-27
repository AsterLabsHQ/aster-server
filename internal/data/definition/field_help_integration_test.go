package definition_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestFieldHelpTextOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "字段填写说明")
	must(t, err)

	const initialHelp = "选择本次处理顺序。\n优先处理紧急事项。"
	const currentHelp = "根据发布窗口选择处理顺序。"
	const restrictedHelp = "仅验证人员填写的说明。"
	const restrictedChildHelp = "填入可供验证的证据链接。"
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Fields[0].HelpText = strings.Repeat("字", 501)
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_help_text")

	definition.Fields[0].HelpText = "  " + initialHelp + "\n"
	definition.Fields[1].HelpText = restrictedHelp
	definition.Fields[1].Kind = "compound"
	definition.Fields[1].Children = []configmodel.CompoundFieldChild{{ID: "proof", Name: "证据网址", Kind: "url", HelpText: " " + restrictedChildHelp + " "}}
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	first := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "已采用字段说明", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "验证说明"}, "")
	must(t, err)
	assigned, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "角色授权说明", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)

	assertForms := func(expected string) {
		t.Helper()
		create, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(editor), project.ID, "bug")
		must(t, err)
		detail, err := repo.WorkItems.RecordDetailForm(ctx, workItemActor(editor), project.ID, item.ID)
		must(t, err)
		for _, form := range []workitemmodel.RecordForm{create, detail} {
			if len(form.Fields) != 1 || form.Fields[0].ID != "priority" || form.Fields[0].HelpText != expected {
				t.Fatalf("form returned the wrong field metadata: %+v", form.Fields)
			}
		}
		visible, err := repo.WorkItems.RecordDetailForm(ctx, workItemActor(editor), project.ID, assigned.ID)
		must(t, err)
		if len(visible.Fields) != 2 || visible.Fields[1].HelpText != restrictedHelp ||
			len(visible.Fields[1].Children) != 1 || visible.Fields[1].Children[0].HelpText != restrictedChildHelp {
			t.Fatalf("authorized role did not get the restricted field guidance: %+v", visible.Fields)
		}
		schema, err := repo.WorkItems.ProjectRecordSchema(ctx, workItemActor(editor), project.ID)
		must(t, err)
		index := slices.IndexFunc(schema.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == "bug" })
		if index < 0 {
			t.Fatalf("bug type missing from projected schema: %+v", schema.Types)
		}
		bug := schema.Types[index]
		if len(bug.Fields) != 1 || bug.Fields[0].HelpText != expected {
			t.Fatalf("public schema returned the wrong field metadata: %+v", bug.Fields)
		}
		var persisted string
		must(t, db.QueryRowContext(ctx, `SELECT help_text FROM field_defs
			WHERE (tenant_id, project_id, type_id, id) = ($1, $2, 'bug', 'priority')`,
			admin.TenantID, project.ID).Scan(&persisted))
		if persisted != expected {
			t.Fatalf("published runtime field stored %q, want %q", persisted, expected)
		}
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(editor), project.ID)
		must(t, err)
		encoded, err := json.Marshal(workspace)
		must(t, err)
		if bytes.Contains(encoded, []byte(restrictedHelp)) || bytes.Contains(encoded, []byte(restrictedChildHelp)) {
			t.Fatal("unscoped workspace disclosed restricted field guidance")
		}
	}
	assertForms(initialHelp)
	if first.Definition == nil {
		t.Fatal("published template lost the field definitions")
	}
	definition = *first.Definition
	definition.Fields[0].HelpText = currentHelp
	second := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	assertForms(initialHelp)
	_, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, 1, *second.Definition)
	must(t, err)
	assertForms(currentHelp)

	// An independent template owns its field definitions and can publish a new
	// revision without changing an existing project that adopted its prior one.
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		SpaceID: space.ID, Name: "说明模板", DraftOnly: true,
	})
	must(t, err)
	publishTemplate := func(draftRevision int64, helpText string) int64 {
		t.Helper()
		definition.Fields[0].HelpText = helpText
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: draftRevision, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release.Revision
	}
	templateRevision := publishTemplate(1, initialHelp)
	input := configmodel.CreateProjectInput{Name: "模板说明采用项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRevision}
	preview, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(admin), input)
	must(t, err)
	input.PreviewHash = preview.PreviewHash
	templated, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	publishTemplate(draft.DraftRevision, currentHelp)
	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(admin), templated.ID, "bug")
	must(t, err)
	if len(form.Fields) != 2 || form.Fields[0].HelpText != initialHelp || form.Fields[1].HelpText != restrictedHelp {
		t.Fatalf("template version pin lost the original guidance: %+v", form.Fields)
	}
}
