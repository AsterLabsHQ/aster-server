package store_test

import (
	"encoding/csv"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestRecordRollupFormulasOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联公式空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	definition := rollupFixture()
	rollup := func(id string) store.FormulaExpression { return store.FormulaExpression{Op: "rollup", RollupID: id} }
	field := func(id string) store.FormulaExpression { return store.FormulaExpression{Op: "field", FieldID: id} }
	number := func(value string) store.FormulaExpression {
		return store.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage(value)}
	}
	formula := func(id string, expression store.FormulaExpression) {
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: id})
		definition.Fields = append(definition.Fields, store.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "number", Expression: expression}})
	}
	formula("related-count", rollup("visible-count"))
	formula("related-done", store.FormulaExpression{Op: "rollup", RollupID: "visible-status", StatusCategory: "done"})
	formula("direct-sum", rollup("direct-amount"))
	formula("adjusted", store.FormulaExpression{Op: "add", Args: []store.FormulaExpression{field("direct-sum"), number("0.3")}})
	formula("visible-fallback", store.FormulaExpression{Op: "coalesce", Args: []store.FormulaExpression{rollup("visible-amount"), number("0")}})
	formula("hidden-branch", store.FormulaExpression{Op: "if", Args: []store.FormulaExpression{
		{Op: "literal", Kind: "boolean", Value: json.RawMessage("false")}, rollup("visible-amount"), number("9"),
	}})
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "关联公式模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "跨工作项实时公式", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	root := create(store.CreateRecordInput{TypeID: "portfolio", Title: "可见交付汇总", AssigneeIDs: []string{member.MemberID}})
	empty := create(store.CreateRecordInput{TypeID: "portfolio", Title: "没有关联的汇总"})
	one := create(store.CreateRecordInput{TypeID: "gate", Title: "可见入口一", AssigneeIDs: []string{member.MemberID}})
	two := create(store.CreateRecordInput{TypeID: "gate", Title: "可见入口二", AssigneeIDs: []string{member.MemberID}})
	hidden := create(store.CreateRecordInput{TypeID: "gate", Title: "不可见入口"})
	work := func(title, amount string, finance bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "work", Title: title, Values: map[string]json.RawMessage{"amount": json.RawMessage(amount)}}
		if finance {
			input.RoleAssignments = map[string][]string{"finance": {member.MemberID}}
		}
		return create(input)
	}
	shared, small := work("两个入口共有", "9007199254740993.1", true), work("小数金额", "0.2", true)
	private := work("可见但报价受字段权限约束", "7", false)
	behindHidden := work("只能经过隐藏入口到达", "100", true)
	archived := work("归档工作项", "500", true)
	twoPaths := []store.Link{{RelationID: "work-gates", SourceID: shared.ID, TargetID: one.ID},
		{RelationID: "work-gates", SourceID: shared.ID, TargetID: two.ID}}
	for _, edge := range append([]store.Link{
		{RelationID: "portfolio-gates", SourceID: root.ID, TargetID: one.ID},
		{RelationID: "portfolio-gates", SourceID: root.ID, TargetID: two.ID},
		{RelationID: "portfolio-gates", SourceID: root.ID, TargetID: hidden.ID},
		{RelationID: "work-gates", SourceID: small.ID, TargetID: one.ID},
		{RelationID: "work-gates", SourceID: private.ID, TargetID: two.ID},
		{RelationID: "work-gates", SourceID: behindHidden.ID, TargetID: hidden.ID},
		{RelationID: "work-gates", SourceID: archived.ID, TargetID: one.ID},
		{RelationID: "portfolio-work", SourceID: root.ID, TargetID: shared.ID},
		{RelationID: "portfolio-work", SourceID: root.ID, TargetID: small.ID},
	}, twoPaths...) {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, edge)
		must(t, err)
	}
	finished := "finished"
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, private.ID, store.UpdateRecordInput{Revision: private.Revision, Status: &finished})
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	assertValues := func(values map[string]json.RawMessage, want map[string]string) {
		t.Helper()
		for id, expected := range want {
			if actual := string(values[id]); actual != expected {
				t.Errorf("formula %s = %q, want %q", id, actual, expected)
			}
		}
	}
	read := func(actor store.Principal, id string) store.Record {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, actor, project.ID, id)
		must(t, err)
		return item
	}
	wantMember := map[string]string{"related-count": `"3"`, "related-done": `"1"`, "direct-sum": `"9007199254740993.3"`,
		"adjusted": `"9007199254740993.6"`, "visible-fallback": "", "hidden-branch": ""}
	assertValues(read(member, root.ID).Values, wantMember)
	assertValues(read(admin, root.ID).Values, map[string]string{"related-count": `"4"`, "visible-fallback": `"9007199254741100.3"`, "hidden-branch": `"9"`})
	assertValues(read(member, empty.ID).Values, map[string]string{"related-count": `"0"`, "related-done": `"0"`, "direct-sum": "",
		"adjusted": "", "visible-fallback": `"0"`, "hidden-branch": `"9"`})
	rawRollups, err := readWorkItemRecordRollups(repo, ctx, member, project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rawRollups, "visible-amount", "9007199254740993.3")

	wanted := []string{"adjusted", "related-count", "related-done", "visible-fallback", "hidden-branch"}
	page, err := queryRecords(repo, ctx, member, project.ID, store.RecordQueryInput{TypeIDs: []string{"portfolio"}, FieldIDs: &wanted})
	must(t, err)
	if len(page.Items) != 2 {
		t.Fatalf("query did not return both formula roots: %+v", page)
	}
	for _, item := range page.Items {
		switch item.ID {
		case root.ID:
			assertValues(item.Values, map[string]string{"adjusted": wantMember["adjusted"], "direct-sum": "", "related-count": `"3"`,
				"related-done": `"1"`, "visible-fallback": "", "hidden-branch": ""})
		case empty.ID:
			assertValues(item.Values, map[string]string{"related-count": `"0"`, "visible-fallback": `"0"`})
		default:
			t.Fatalf("unexpected formula query record: %s", item.ID)
		}
	}
	export, err := exportRecords(repo, ctx, member, project.ID, recordExportInput{RecordIDs: []string{root.ID}, Columns: wanted})
	must(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(export.CSV))).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(rows, [][]string{wanted, {"9007199254740993.6", "3", "1", "", ""}}) {
		t.Fatalf("CSV lost decimal precision or exposed withheld inputs: %+v", rows)
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "关联汇总全景", SpaceID: space.ID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "portfolio"}},
		Columns: []store.PanoramaViewColumn{{ID: "total", Name: "总量", Mappings: []store.PanoramaViewColumnMapping{{
			ProjectID: project.ID, TypeID: "portfolio", FieldID: "adjusted",
		}}}},
	})
	must(t, err)
	panorama, err := queryPanoramaView(repo, ctx, member, view.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(panorama.Items) != 2 {
		t.Fatalf("panorama did not return both formula records: %+v", panorama)
	}
	for _, item := range panorama.Items {
		switch item.Record.ID {
		case root.ID:
			assertValues(item.Record.Values, map[string]string{"total": wantMember["adjusted"]})
		case empty.ID:
			assertValues(item.Record.Values, map[string]string{"total": ""})
		default:
			t.Fatalf("unexpected panorama formula record: %s", item.Record.ID)
		}
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, member, project.ID)
	must(t, err)
	foundRoot := false
	for _, item := range workspace.Records {
		if item.ID == root.ID {
			foundRoot = true
			assertValues(item.Values, wantMember)
		}
	}
	if !foundRoot {
		t.Fatal("workspace omitted the formula root")
	}
	app := issueEventTestPrincipal(t, repo, installLinkTestApplication(t, repo, admin, project, "关联公式读应用", "viewer",
		[]string{store.ApplicationScopeWorkItemsRead}), nil)
	assertValues(read(app, root.ID).Values, map[string]string{"related-count": `"0"`, "related-done": `"0"`, "adjusted": "",
		"visible-fallback": `"0"`, "hidden-branch": `"9"`})

	// The result follows current edges, while the root keeps its original revision.
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(admin), project.ID, twoPaths[0]))
	assertValues(read(member, root.ID).Values, wantMember)
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(admin), project.ID, twoPaths[1]))
	assertValues(read(member, root.ID).Values, map[string]string{"related-count": `"2"`, "related-done": `"1"`, "adjusted": wantMember["adjusted"]})
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, small.ID, store.UpdateRecordInput{
		Revision: small.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("1.2")},
	})
	must(t, err)
	recomputed := read(member, root.ID)
	assertValues(recomputed.Values, map[string]string{"adjusted": `"9007199254740994.6"`})
	if recomputed.Revision != root.Revision {
		t.Fatalf("recomputation wrote the source record: %+v", recomputed)
	}
	var stored bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ?| $4::text[] FROM records WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		admin.TenantID, project.ID, root.ID, wanted).Scan(&stored))
	if stored {
		t.Fatal("a dynamic actor-specific projection was persisted in attributes")
	}
}
