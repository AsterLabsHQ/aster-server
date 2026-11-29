package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBusinessLineDetailFormsThroughImportedTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}

	config := detailFormRoutingTestConfiguration()
	source, err := repo.CreateSpace(ctx, admin, "详情布局模板来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, admin, "采用详情布局的空间")
	must(t, err)
	_, err = repo.ReplaceSpaceBusinessLines(ctx, admin, source.ID, store.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "source-review", Name: "原空间复核", Active: true, RoutingKey: "review"}},
	})
	must(t, err)
	lines := []store.BusinessLineDefinition{
		{ID: "verification", Name: "目标空间复核", Active: true},
		{ID: "verification-child", Name: "子业务", Active: true, ParentID: "verification"},
	}
	directory, err := repo.ReplaceSpaceBusinessLines(ctx, admin, target.ID, store.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "业务线详情表单模板", SpaceID: source.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	draft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &config,
	})
	must(t, err)
	published, err := repo.PublishTemplateDraft(ctx, admin, template.ID, draft.DraftRevision)
	must(t, err)
	targetDraft, err := repo.SpaceDraft(ctx, admin, target.ID)
	must(t, err)
	importInput := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: published.Revision, ExpectedDraftRevision: targetDraft.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "issue"}},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, admin, target.ID, importInput)
	must(t, err)
	if !importPreview.CanImport {
		t.Fatalf("could not import the type and its dependent forms: %+v", importPreview)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, admin, target.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	release, err := repo.PublishSpaceDraft(ctx, admin, target.ID, imported.Revision)
	must(t, err)
	if !slices.ContainsFunc(release.Configuration.Forms, func(form store.SpaceForm) bool {
		return form.ID == "line-detail" && form.DetailLayout != nil && len(form.DetailLayout.Tabs) == 3
	}) {
		t.Fatal("import and release discarded the authored detail layout")
	}
	_, err = repo.SetSpaceMember(ctx, admin, target.ID, editor.MemberID, "member")
	must(t, err)
	memberRelease, err := repo.SpaceRelease(ctx, editor, target.ID, release.Revision)
	must(t, err)
	if slices.ContainsFunc(memberRelease.Configuration.Forms, func(form store.SpaceForm) bool { return form.DetailLayout != nil }) {
		t.Fatal("a non-admin definition response exposed unfiltered layout metadata")
	}
	build := store.CreateProjectInput{Name: "使用复核详情布局", SpaceID: target.ID, SpaceReleaseRevision: release.Revision}
	preflight, err := repo.PreviewProjectCreation(ctx, admin, build)
	must(t, err)
	if routing := preflight.Dependencies.BusinessLineRouting; !preflight.CanCreate || routing == nil ||
		!reflect.DeepEqual(routing.Bindings, []store.ProjectCreationRoutingBinding{{Key: "review", BusinessLineIDs: []string{}}}) ||
		!slices.ContainsFunc(preflight.Issues, func(issue store.ProjectSpaceReleaseIssue) bool {
			return issue.Code == "project_creation_business_line_routing_unmapped"
		}) {
		t.Fatalf("preflight did not report the layout's unmapped target-space routing key: %+v", preflight)
	}
	lines[0].RoutingKey = "review"
	directory, err = repo.ReplaceSpaceBusinessLines(ctx, admin, target.ID, store.ReplaceBusinessLineDirectoryInput{
		Revision: directory.Revision, Items: lines,
	})
	must(t, err)
	build.PreviewHash = preflight.PreviewHash
	_, err = repo.CreateProject(ctx, admin, build)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	build.PreviewHash = ""
	preflight, err = repo.PreviewProjectCreation(ctx, admin, build)
	must(t, err)
	if routing := preflight.Dependencies.BusinessLineRouting; !preflight.CanCreate || routing == nil ||
		routing.DirectoryRevision != directory.Revision ||
		!reflect.DeepEqual(routing.Bindings, []store.ProjectCreationRoutingBinding{{Key: "review", BusinessLineIDs: []string{"verification"}}}) {
		t.Fatalf("preflight did not resolve the layout key against the new target directory: %+v", preflight)
	}
	build.PreviewHash = preflight.PreviewHash
	project, err := repo.CreateProject(ctx, admin, build)
	must(t, err)
	for _, member := range []store.Principal{reviewer, editor} {
		_, err := repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "读取工作项详情", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	app := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})

	create := func(title, lineID string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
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
	assertForm := func(actor store.Principal, record store.Record, formID string, fieldIDs ...string) store.RecordForm {
		t.Helper()
		form, err := repo.RecordDetailForm(ctx, actor, project.ID, record.ID)
		must(t, err)
		var actual []string
		for _, field := range form.Fields {
			actual = append(actual, field.ID)
		}
		if form.ID != formID || form.RecordRevision != record.Revision || !slices.Equal(actual, fieldIDs) {
			t.Fatalf("actor %+v got form %q at revision %d with fields %v, want %q at revision %d with fields %v",
				actor, form.ID, form.RecordRevision, actual, formID, record.Revision, fieldIDs)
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
	wantPublic := &store.RecordDetailLayout{Tabs: []store.RecordDetailTab{
		{ID: "overview", Name: "概况", Groups: []store.SpaceDetailGroup{{ID: "main", Name: "摘要", FieldIDs: []string{"summary"}}}},
		{ID: "verification", Name: "复核", Groups: []store.SpaceDetailGroup{{ID: "main", Name: "材料", FieldIDs: []string{"evidence"}}}},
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

	_, err = repo.UpdateRecord(ctx, editor, project.ID, moving.ID, store.UpdateRecordInput{
		Revision: moving.Revision, Values: map[string]json.RawMessage{"secret": json.RawMessage(`"越权写入"`)},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	childID := "verification-child"
	clearEvidence := map[string]json.RawMessage{"evidence": json.RawMessage("null")}
	_, err = repo.UpdateRecord(ctx, editor, project.ID, moving.ID, store.UpdateRecordInput{
		Revision: moving.Revision, BusinessLineID: &childID, Values: clearEvidence,
	})
	requireDomainError(t, err, http.StatusBadRequest, "detail_form_required_field")
	afterFailure, err := repo.Record(ctx, editor, project.ID, moving.ID)
	must(t, err)
	if afterFailure.BusinessLineID != moving.BusinessLineID || afterFailure.Revision != moving.Revision ||
		string(afterFailure.Values["evidence"]) != string(moving.Values["evidence"]) {
		t.Fatalf("a rejected mixed edit changed the record: %+v", afterFailure)
	}
	moved, err := repo.UpdateRecord(ctx, editor, project.ID, moving.ID, store.UpdateRecordInput{
		Revision: moving.Revision, BusinessLineID: &childID,
	})
	must(t, err)
	assertForm(editor, moved, "default-detail", "summary")
	moved, err = repo.UpdateRecord(ctx, editor, project.ID, moved.ID, store.UpdateRecordInput{
		Revision: moved.Revision, Values: clearEvidence,
	})
	must(t, err)
	if _, ok := moved.Values["evidence"]; ok {
		t.Fatalf("expected the field to be clearable after reassignment: %+v", moved.Values)
	}

	lines[0].Active = false
	_, err = repo.ReplaceSpaceBusinessLines(ctx, admin, target.ID, store.ReplaceBusinessLineDirectoryInput{
		Revision: directory.Revision, Items: lines,
	})
	must(t, err)
	assertForm(editor, routed, "line-detail", "evidence", "summary")
	assertForm(reviewer, routed, "qa-line-detail", "summary", "secret", "evidence")
	assertForm(editor, moved, "default-detail", "summary")
}

func detailFormRoutingTestConfiguration() store.SpaceConfiguration {
	detail := func(id string, fields ...store.SpaceFormField) store.SpaceForm {
		return store.SpaceForm{ID: id, Key: id, Name: id, TypeID: "issue", Context: "detail", Fields: fields}
	}
	summary := store.SpaceFormField{FieldID: "summary"}
	evidence := store.SpaceFormField{FieldID: "evidence", Required: true}
	secret := store.SpaceFormField{FieldID: "secret"}
	tab := func(id, name, groupName string, ids ...string) store.SpaceDetailTab {
		return store.SpaceDetailTab{ID: id, Name: name,
			Groups: []store.SpaceDetailGroup{{ID: "main", Name: groupName, FieldIDs: ids}}}
	}
	line := detail("line-detail", evidence, summary, secret)
	line.DetailLayout = &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{
		tab("overview", "概况", "摘要", "summary"), tab("verification", "复核", "材料", "evidence"),
		tab("private", "内部标签", "内部组", "secret"),
	}}
	qaLine := detail("qa-line-detail", summary, secret, evidence)
	qaLine.DetailLayout = &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{
		tab("overview", "概况", "摘要", "summary"), tab("verification", "复核", "资料", "secret", "evidence"),
	}}
	return store.SpaceConfiguration{
		Revision: 1,
		Types: []store.SpaceType{{
			ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"qa", "observer"},
			FieldBindings: []store.SpaceFieldBinding{
				{FieldID: "summary"}, {FieldID: "evidence"},
				{FieldID: "secret", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}},
			},
			DetailFormID: "default-detail",
			DetailFormVariants: []store.SpaceDetailFormVariant{
				{FormID: "qa-line-detail", BusinessLineKey: "review", RoleIDs: []string{"qa", "observer"}},
				{FormID: "line-detail", BusinessLineKey: "review"},
				{FormID: "qa-detail", RoleIDs: []string{"qa"}},
			},
		}},
		Fields: []store.SpaceField{
			{ID: "summary", Key: "summary", Name: "摘要", Kind: "text"},
			{ID: "evidence", Key: "evidence", Name: "凭据", Kind: "text"},
			{ID: "secret", Key: "secret", Name: "内部说明", Kind: "text"},
		},
		Roles: []store.SpaceRole{
			{ID: "qa", Key: "qa", Name: "复核人"},
			{ID: "observer", Key: "observer", Name: "观察人"},
		},
		Forms: []store.SpaceForm{
			detail("default-detail", summary),
			qaLine,
			line,
			detail("qa-detail", summary, secret),
		},
	}
}
