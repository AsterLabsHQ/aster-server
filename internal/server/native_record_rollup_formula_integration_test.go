package server_test

import (
	"encoding/csv"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordRollupFormulasOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联公式空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member.MemberID, "member")
	must(t, err)
	definition := viewFixtureRollupDefinition()
	rollup := func(id string) configmodel.FormulaExpression {
		return configmodel.FormulaExpression{Op: "rollup", RollupID: id}
	}
	field := func(id string) configmodel.FormulaExpression {
		return configmodel.FormulaExpression{Op: "field", FieldID: id}
	}
	number := func(value string) configmodel.FormulaExpression {
		return configmodel.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage(value)}
	}
	formula := func(id string, expression configmodel.FormulaExpression) {
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: id})
		definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: expression}})
	}
	formula("related-count", rollup("visible-count"))
	formula("related-done", configmodel.FormulaExpression{Op: "rollup", RollupID: "visible-status", StatusCategory: "done"})
	formula("direct-sum", rollup("direct-amount"))
	formula("adjusted", configmodel.FormulaExpression{Op: "add", Args: []configmodel.FormulaExpression{field("direct-sum"), number("0.3")}})
	formula("visible-fallback", configmodel.FormulaExpression{Op: "coalesce", Args: []configmodel.FormulaExpression{rollup("visible-amount"), number("0")}})
	formula("hidden-branch", configmodel.FormulaExpression{Op: "if", Args: []configmodel.FormulaExpression{
		{Op: "literal", Kind: "boolean", Value: json.RawMessage("false")}, rollup("visible-amount"), number("9"),
	}})
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{
		Name: "关联公式模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "跨工作项实时公式", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	root := create(workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "可见交付汇总", AssigneeIDs: []string{member.MemberID}})
	empty := create(workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "没有关联的汇总"})
	one := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "可见入口一", AssigneeIDs: []string{member.MemberID}})
	two := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "可见入口二", AssigneeIDs: []string{member.MemberID}})
	hidden := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "不可见入口"})
	work := func(title, amount string, finance bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "work", Title: title, Values: map[string]json.RawMessage{"amount": json.RawMessage(amount)}}
		if finance {
			input.RoleAssignments = map[string][]string{"finance": {member.MemberID}}
		}
		return create(input)
	}
	shared, small := work("两个入口共有", "9007199254740993.1", true), work("小数金额", "0.2", true)
	private := work("可见但报价受字段权限约束", "7", false)
	behindHidden := work("只能经过隐藏入口到达", "100", true)
	archived := work("归档工作项", "500", true)
	twoPaths := []workitemmodel.Link{{RelationID: "work-gates", SourceID: shared.ID, TargetID: one.ID},
		{RelationID: "work-gates", SourceID: shared.ID, TargetID: two.ID}}
	for _, edge := range append([]workitemmodel.Link{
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
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, edge)
		must(t, err)
	}
	finished := "finished"
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, Status: &finished})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	assertValues := func(values map[string]json.RawMessage, want map[string]string) {
		t.Helper()
		for id, expected := range want {
			if actual := string(values[id]); actual != expected {
				t.Errorf("formula %s = %q, want %q", id, actual, expected)
			}
		}
	}
	read := func(actor testworld.Actor, id string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, id)
		must(t, err)
		return item
	}
	wantMember := map[string]string{"related-count": `"3"`, "related-done": `"1"`, "direct-sum": `"9007199254740993.3"`,
		"adjusted": `"9007199254740993.6"`, "visible-fallback": "", "hidden-branch": ""}
	assertValues(read(member, root.ID).Values, wantMember)
	assertValues(read(admin, root.ID).Values, map[string]string{"related-count": `"4"`, "visible-fallback": `"9007199254741100.3"`, "hidden-branch": `"9"`})
	assertValues(read(member, empty.ID).Values, map[string]string{"related-count": `"0"`, "related-done": `"0"`, "direct-sum": "",
		"adjusted": "", "visible-fallback": `"0"`, "hidden-branch": `"9"`})
	rawRollups, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, member), project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rawRollups, "visible-amount", "9007199254740993.3")

	wanted := []string{"adjusted", "related-count", "related-done", "visible-fallback", "hidden-branch"}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"portfolio"}, FieldIDs: &wanted})
	must(t, err)
	if len(page.Items) != 2 {
		t.Fatalf("query did not return both formula roots: %+v", page)
	}
	board, err := repo.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, workitemquery.RecordGroupInput{
		Query:   &workitemquery.RecordQueryInput{TypeIDs: []string{"portfolio"}},
		GroupBy: workitemquery.RecordGroupBy{Property: "status"}, FieldIDs: &wanted,
		Windows: []workitemquery.RecordGroupWindow{{StatusID: root.Status, Limit: 2}},
	})
	must(t, err)
	if len(board.Windows) != 1 || len(board.Windows[0].Items) != 2 {
		t.Fatal("expected both formula roots in the window")
	}
	for i, card := range board.Windows[0].Items {
		if !reflect.DeepEqual(card.Record, page.Items[i]) {
			t.Errorf("board rollup projection differs from query for %s", card.Record.ID)
		}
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
	export, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, workitemquery.RecordExportInput{RecordIDs: []string{root.ID}, Columns: wanted})
	must(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(export.CSV))).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(rows, [][]string{wanted, {"9007199254740993.6", "3", "1", "", ""}}) {
		t.Fatalf("CSV lost decimal precision or exposed withheld inputs: %+v", rows)
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "关联汇总全景", SpaceID: space.ID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "portfolio"}},
		Columns: []viewsmodel.PanoramaViewColumn{{ID: "total", Name: "总量", Mappings: []viewsmodel.PanoramaViewColumnMapping{{
			ProjectID: project.ID, TypeID: "portfolio", FieldID: "adjusted",
		}}}},
	})
	must(t, err)
	panorama, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, member), view.ID, panoramafixture.ViewQueryInput{})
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
	projectRecords, err := repo.ProjectRecords(ctx, workItemActorForAPITest(t, member), project.ID)
	must(t, err)
	foundRoot := false
	for _, item := range projectRecords {
		if item.ID == root.ID {
			foundRoot = true
			assertValues(item.Values, wantMember)
		}
	}
	if !foundRoot {
		t.Fatal("project list omitted the formula root")
	}
	app := issueViewFixtureApp(t, repo, installViewFixtureApp(t, repo, admin, project, "关联公式读应用", "viewer",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead}), nil)
	assertValues(read(app, root.ID).Values, map[string]string{"related-count": `"0"`, "related-done": `"0"`, "adjusted": "",
		"visible-fallback": `"0"`, "hidden-branch": `"9"`})

	// The result follows current edges, while the root keeps its original revision.
	must(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, twoPaths[0]))
	assertValues(read(member, root.ID).Values, wantMember)
	must(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, twoPaths[1]))
	assertValues(read(member, root.ID).Values, map[string]string{"related-count": `"2"`, "related-done": `"1"`, "adjusted": wantMember["adjusted"]})
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, small.ID, workitemtx.UpdateRecordTxInput{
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
