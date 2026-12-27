package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestBusinessLineDetailFormsThroughImportedTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}

	config := detailFormRoutingTestConfiguration()
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "详情布局模板来源")
	must(t, err)
	target, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "采用详情布局的空间")
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), source.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: "source-review", Name: "原空间复核", Active: true, RoutingKey: "review"}},
	})
	must(t, err)
	lines := []definitionmodel.BusinessLineDefinition{
		{ID: "verification", Name: "目标空间复核", Active: true},
		{ID: "verification-child", Name: "子业务", Active: true, ParentID: "verification"},
	}
	directory, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "业务线详情表单模板", SpaceID: source.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, target.ID, config)
	must(t, err)
	if !slices.ContainsFunc(release.Definition.Forms, func(form configmodel.ProjectForm) bool {
		return form.ID == "line-detail" && form.DetailLayout != nil && len(form.DetailLayout.Tabs) == 3
	}) {
		t.Fatal("import and release discarded the authored detail layout")
	}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), target.ID, editor.MemberID, "member")
	must(t, err)
	build := configmodel.CreateProjectInput{Name: "使用复核详情布局", SpaceID: target.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	preflight, err := previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := preflight.Dependencies.BusinessLineRouting; !preflight.CanCreate || routing == nil ||
		!reflect.DeepEqual(routing.Bindings, []configmodel.ProjectCreationRoutingBinding{{Key: "review", BusinessLineIDs: []string{}}}) ||
		!slices.ContainsFunc(preflight.Issues, func(issue configmodel.ConfigurationIssue) bool {
			return issue.Code == "project_creation_business_line_routing_unmapped"
		}) {
		t.Fatalf("preflight did not report the layout's unmapped target-space routing key: %+v", preflight)
	}
	lines[0].RoutingKey = "review"
	directory, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Revision: directory.Revision, Items: lines,
	})
	must(t, err)
	build.PreviewHash = preflight.PreviewHash
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(admin), build)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	build.PreviewHash = ""
	preflight, err = previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := preflight.Dependencies.BusinessLineRouting; !preflight.CanCreate || routing == nil ||
		routing.DirectoryRevision != directory.Revision ||
		!reflect.DeepEqual(routing.Bindings, []configmodel.ProjectCreationRoutingBinding{{Key: "review", BusinessLineIDs: []string{"verification"}}}) {
		t.Fatalf("preflight did not resolve the layout key against the new target directory: %+v", preflight)
	}
	build.PreviewHash = preflight.PreviewHash
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), build)
	must(t, err)
	for _, member := range []testworld.Actor{reviewer, editor} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "读取工作项详情", "viewer", []string{"work_items:read"})
	app := issueEventTestPrincipal(t, repo, credential, []string{"work_items:read"})

	create := func(title, lineID string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "issue", Title: title, BusinessLineID: lineID,
			RoleAssignments: map[string][]string{"qa": {reviewer.MemberID}},
			Values: map[string]json.RawMessage{
				"summary": json.RawMessage(`"概况"`), "evidence": json.RawMessage(`"复核凭据"`),
				"secret": json.RawMessage(`"内部数据"`),
			},
		}, "")
		must(t, err)
		return record
	}
	assertForm := func(actor testworld.Actor, record workitemmodel.Record, formID string, fieldIDs ...string) workitemmodel.RecordForm {
		t.Helper()
		form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActor(actor), project.ID, record.ID)
		must(t, err)
		var actual []string
		for _, field := range form.Fields {
			actual = append(actual, field.ID)
		}
		if form.ID != formID || !form.RecordRevision.Valid() || !slices.Equal(actual, fieldIDs) {
			t.Fatalf("actor %+v got form %q at revision %q with fields %v, want %q with fields %v",
				actor, form.ID, form.RecordRevision, actual, formID, fieldIDs)
		}
		return form
	}
	routed := create("按业务线复核", "verification")
	moving := create("改派事项", "verification")
	child := create("子业务事项", "verification-child")
	unassigned := create("未归属事项", "")

	reviewForm := assertForm(reviewer, routed, "qa-line-detail", "summary", "secret", "evidence")
	if reviewForm.DetailLayout == nil || len(reviewForm.DetailLayout.Tabs) != 2 ||
		!slices.Equal(reviewForm.DetailLayout.Tabs[1].Groups[0].FieldIDs, []string{"secret", "evidence"}) {
		t.Fatalf("the selected reviewer form lost authored order or readable fields: %+v", reviewForm.DetailLayout)
	}
	lineForm := assertForm(editor, routed, "line-detail", "evidence", "summary")
	if !lineForm.Fields[0].Required || lineForm.Fields[0].ReadOnly {
		t.Fatalf("the editor's line-specific evidence field was not editable and required: %+v", lineForm.Fields[0])
	}
	appForm := assertForm(app, routed, "line-detail", "evidence", "summary")
	wantPublic := &workitemmodel.RecordDetailLayout{Tabs: []workitemmodel.RecordDetailTab{
		{ID: "overview", Name: "概况", Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "main", Name: "摘要", FieldIDs: []string{"summary"}}}},
		{ID: "verification", Name: "复核", Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "main", Name: "材料", FieldIDs: []string{"evidence"}}}},
	}}
	if !appForm.Fields[0].ReadOnly || !reflect.DeepEqual(lineForm.DetailLayout, wantPublic) || !reflect.DeepEqual(appForm.DetailLayout, wantPublic) {
		t.Fatalf("layout read granted a hidden field or changed order/writability: %+v / %+v", lineForm, appForm)
	}
	assertForm(reviewer, child, "qa-detail", "summary", "secret")
	flatChild := assertForm(editor, child, "default-detail", "summary")
	if flatChild.DetailLayout != nil {
		t.Fatalf("a legacy flat form received an unexpected layout: %+v", flatChild.DetailLayout)
	}
	assertForm(app, child, "default-detail", "summary")
	assertForm(reviewer, unassigned, "qa-detail", "summary", "secret")
	assertForm(editor, unassigned, "default-detail", "summary")

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, moving.ID, workitemtx.UpdateRecordTxInput{
		Revision: moving.Revision, Values: map[string]json.RawMessage{"secret": json.RawMessage(`"越权写入"`)},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	childID := "verification-child"
	clearEvidence := map[string]json.RawMessage{"evidence": json.RawMessage("null")}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, moving.ID, workitemtx.UpdateRecordTxInput{
		Revision: moving.Revision, BusinessLineID: &childID, Values: clearEvidence,
	})
	requireDomainError(t, err, http.StatusBadRequest, "detail_form_required_field")
	afterFailure, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, moving.ID)
	must(t, err)
	if afterFailure.BusinessLineID != moving.BusinessLineID || afterFailure.Revision != moving.Revision ||
		string(afterFailure.Values["evidence"]) != string(moving.Values["evidence"]) {
		t.Fatalf("a rejected mixed edit changed the record: %+v", afterFailure)
	}
	moved, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, moving.ID, workitemtx.UpdateRecordTxInput{
		Revision: moving.Revision, BusinessLineID: &childID,
	})
	must(t, err)
	assertForm(editor, moved, "default-detail", "summary")
	moved, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, moved.ID, workitemtx.UpdateRecordTxInput{
		Revision: moved.Revision, Values: clearEvidence,
	})
	must(t, err)
	if _, ok := moved.Values["evidence"]; ok {
		t.Fatalf("expected the field to be clearable after reassignment: %+v", moved.Values)
	}

	lines[0].Active = false
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Revision: directory.Revision, Items: lines,
	})
	must(t, err)
	assertForm(editor, routed, "line-detail", "evidence", "summary")
	assertForm(reviewer, routed, "qa-line-detail", "summary", "secret", "evidence")
	assertForm(editor, moved, "default-detail", "summary")
}

func detailFormRoutingTestConfiguration() configmodel.ProjectDefinition {
	detail := func(id string, fields ...configmodel.ProjectFormField) configmodel.ProjectForm {
		return configmodel.ProjectForm{ID: id, Key: id, Name: id, TypeID: "issue", Context: "detail", Fields: fields}
	}
	summary := configmodel.ProjectFormField{FieldID: "summary"}
	evidence := configmodel.ProjectFormField{FieldID: "evidence", Required: true}
	secret := configmodel.ProjectFormField{FieldID: "secret"}
	tab := func(id, name, groupName string, ids ...string) configmodel.ProjectDetailLayoutTab {
		return configmodel.ProjectDetailLayoutTab{ID: id, Name: name,
			Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "main", Name: groupName, FieldIDs: ids}}}
	}
	line := detail("line-detail", evidence, summary, secret)
	line.DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{
		tab("overview", "概况", "摘要", "summary"), tab("verification", "复核", "材料", "evidence"),
		tab("private", "内部标签", "内部组", "secret"),
	}}
	qaLine := detail("qa-line-detail", summary, secret, evidence)
	qaLine.DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{
		tab("overview", "概况", "摘要", "summary"), tab("verification", "复核", "资料", "secret", "evidence"),
	}}
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{
			ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"qa", "observer"},
			FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "summary"}, {FieldID: "evidence"},
				{FieldID: "secret", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}},
			},
			DetailFormID: "default-detail",
			DetailFormVariants: []configmodel.ProjectDetailFormVariant{
				{FormID: "qa-line-detail", BusinessLineKey: "review", RoleIDs: []string{"qa", "observer"}},
				{FormID: "line-detail", BusinessLineKey: "review"},
				{FormID: "qa-detail", RoleIDs: []string{"qa"}},
			},
		}},
		Fields: []configmodel.ProjectField{
			{ID: "summary", Key: "summary", Name: "摘要", Kind: "text"},
			{ID: "evidence", Key: "evidence", Name: "凭据", Kind: "text"},
			{ID: "secret", Key: "secret", Name: "内部说明", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "qa", Key: "qa", Name: "复核人"},
			{ID: "observer", Key: "observer", Name: "观察人"},
		},
		Forms: []configmodel.ProjectForm{
			detail("default-detail", summary),
			qaLine,
			line,
			detail("qa-detail", summary, secret),
		},
	}
}
