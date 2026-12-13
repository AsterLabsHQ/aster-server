package server_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaViewQueryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	other := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}

	newSource := func(name string) (definitionmodel.Project, configmodel.ProjectDefinition) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), name)
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Revision = 1
		draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		draft.Types[1].Visibility = "participants"

		release := publishViewFixtureTemplate(t, repo, owner, space.ID, draft)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project, draft
	}
	first, firstDraft := newSource("全景视图来源甲")
	second, secondDraft := newSource("全景视图来源乙")
	hidden, _ := newSource("隐藏的来源")
	for _, project := range []definitionmodel.Project{first, second} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}
	for _, memberID := range []string{viewer.MemberID, other.MemberID} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), first.SpaceID, memberID, "member")
		must(t, err)
	}
	issue := func(project definitionmodel.Project, kind, title, priority string, qa bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)}}
		if kind == "bug" {
			input.Values["evidence"] = json.RawMessage(`"只有审核角色可见"`)
		}
		if qa && kind == "bug" {
			input.RoleAssignments = map[string][]string{"qa": {viewer.MemberID}}
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, input, "")
		must(t, err)
		_, err = db.ExecContext(ctx, "UPDATE records SET created_at = '2026-01-01T12:30:00Z' WHERE tenant_id=$1 AND project_id=$2 AND id=$3",
			owner.TenantID, project.ID, record.ID)
		must(t, err)
		return record
	}
	a := issue(first, "bug", "Echo", "urgent", true)
	b := issue(first, "bug", "echo", "urgent", false)
	c := issue(second, "bug", "ECHO", "urgent", false)
	d := issue(first, "bug", "Zebra", "urgent", false)
	e := issue(second, "bug", "Alpha", "urgent", false)
	issue(first, "bug", "筛掉普通缺陷", "normal", false)
	issue(hidden, "bug", "没有来源项目权限", "urgent", false)
	issue(first, "requirement", "没有实例参与资格", "urgent", false)
	archived := issue(second, "bug", "已有归档缺陷", "urgent", false)
	_, err := repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), second.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, second.ID, archived.ID), true)
	must(t, err)

	filter := &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)},
		{Any: []viewsmodel.RecordQueryFilter{{FieldID: "priority", Operator: "is_set"}}},
	}}
	settings := viewsmodel.PanoramaViewInput{
		Name: "全景汇总", SpaceID: first.SpaceID, Visibility: "shared", Sort: "title_asc",
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: second.ID, TypeID: "bug", Filter: filter},
			{ProjectID: first.ID, TypeID: "bug", Filter: filter},
			{ProjectID: hidden.ID, TypeID: "bug", Filter: filter},
			{ProjectID: first.ID, TypeID: "requirement"},
		},
		Columns: []viewsmodel.PanoramaViewColumn{
			{ID: "impact", Name: "级别", Mappings: []viewsmodel.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "bug", FieldID: "priority"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
			}},
			{ID: "review-note", Name: "审核备注", Mappings: []viewsmodel.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "bug", FieldID: "evidence"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
			}},
		},
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), settings)
	must(t, err)
	query := func(actor testworld.Actor, input panoramafixture.ViewQueryInput) panoramafixture.ViewPage {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, actor), view.ID, input)
		must(t, err)
		return page
	}
	type key struct{ project, record, title string }
	keys := []key{{first.ID, a.ID, "echo"}, {first.ID, b.ID, "echo"}, {second.ID, c.ID, "echo"},
		{first.ID, d.ID, "zebra"}, {second.ID, e.ID, "alpha"}}
	checkOrder := func(sort string) {
		t.Helper()
		expected := slices.Clone(keys)
		slices.SortFunc(expected, func(x, y key) int {
			compare := 0
			if sort == "title_asc" || sort == "title_desc" {
				compare = cmp.Compare(x.title, y.title)
			}
			if compare == 0 {
				compare = cmp.Compare(x.project, y.project)
			}
			if compare == 0 {
				compare = cmp.Compare(x.record, y.record)
			}
			if sort == "title_desc" || sort == "created_desc" {
				return -compare
			}
			return compare
		})
		var actual []string
		cursor := ""
		for range len(expected) {
			page := query(viewer, panoramafixture.ViewQueryInput{Limit: 1, Cursor: cursor})
			if len(page.Items) != 1 {
				t.Fatalf("sort %s skipped a row after cursor %q: %+v", sort, cursor, page)
			}
			item := page.Items[0]
			actual = append(actual, item.Record.ID)
			spaceName := ""
			if item.Project.ID == first.ID {
				spaceName = first.Name
			}
			if item.Record.CanEdit || item.TypeName != "缺陷" || item.SpaceName != spaceName ||
				item.StatusName != "待处理" || item.StatusCategory != "todo" {
				t.Fatalf("unexpected source metadata: %+v", item)
			}
			if string(item.Record.Values["impact"]) != `"urgent"` || item.DisplayValues["impact"] != "紧急" || item.Record.Values["priority"] != nil {
				t.Fatalf("mapped select value or its display label was projected incorrectly: %+v", item)
			}
			if (item.Record.Values["review-note"] != nil) != (item.Record.ID == a.ID) {
				t.Fatalf("mapped field authorization was not evaluated on this record: %+v", item)
			}
			cursor = page.NextCursor
		}
		want := make([]string, 0, len(expected))
		for _, item := range expected {
			want = append(want, item.record)
		}
		if !slices.Equal(actual, want) || cursor != "" {
			t.Fatalf("sort %s produced %v, want %v and terminal cursor", sort, actual, want)
		}
	}
	checkOrder("title_asc")
	for _, sort := range []string{"title_desc", "created_asc", "created_desc"} {
		view, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.PanoramaViewEditInput{Revision: view.Revision, Sort: &sort})
		must(t, err)
		checkOrder(sort)
	}
	if items := query(other, panoramafixture.ViewQueryInput{}).Items; len(items) != 0 {
		t.Fatalf("home-space membership made source records visible: %+v", items)
	}
	if items := query(viewer, panoramafixture.ViewQueryInput{Search: " EC "}).Items; len(items) != 3 {
		t.Fatalf("expected three globally matching rows, got %+v", items)
	}
	secondDraft.Workflows[0].Statuses[0].Name = "当前新版待处理"
	renamed := publishViewFixtureTemplate(t, repo, owner, second.SpaceID, secondDraft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, owner, second.ID, renamed)
	must(t, err)
	if items := query(viewer, panoramafixture.ViewQueryInput{Search: "Alpha"}).Items; len(items) != 1 || items[0].StatusName != "待处理" {
		t.Fatalf("existing status label was not read from the pinned workflow: %+v", items)
	}
	cursor := query(viewer, panoramafixture.ViewQueryInput{Limit: 1}).NextCursor
	if cursor == "" {
		t.Fatal("fixture did not produce cursor")
	}
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, other), view.ID, panoramafixture.ViewQueryInput{Cursor: cursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, viewer.MemberID))
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, viewer), view.ID, panoramafixture.ViewQueryInput{Cursor: cursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if items := query(viewer, panoramafixture.ViewQueryInput{}).Items; len(items) != 3 {
		t.Fatalf("revoked source still returned records: %+v", items)
	}

	firstDraft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
	published := publishViewFixtureTemplate(t, repo, owner, first.SpaceID, firstDraft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, owner, first.ID, published)
	must(t, err)
	if items := query(viewer, panoramafixture.ViewQueryInput{}).Items; len(items) != 0 {
		t.Fatalf("newly restricted saved filter still selected a source: %+v", items)
	}
}
