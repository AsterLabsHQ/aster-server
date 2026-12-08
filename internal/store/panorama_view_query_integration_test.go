package store_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestPanoramaViewQueryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}

	newSource := func(name string) (store.Project, store.ProjectDefinition) {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name)
		must(t, err)
		draft := sampleProjectDefinition()
		draft.Revision = 1
		draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		draft.Types[1].Visibility = "participants"
		draft, err = saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
		must(t, err)
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project, draft
	}
	first, firstDraft := newSource("全景视图来源甲")
	second, secondDraft := newSource("全景视图来源乙")
	hidden, _ := newSource("隐藏的来源")
	for _, project := range []store.Project{first, second} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}
	for _, memberID := range []string{viewer.MemberID, other.MemberID} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), first.SpaceID, memberID, "member")
		must(t, err)
	}
	issue := func(project store.Project, kind, title, priority string, qa bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: kind, Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)}}
		if kind == "bug" {
			input.Values["evidence"] = json.RawMessage(`"只有审核角色可见"`)
		}
		if qa && kind == "bug" {
			input.RoleAssignments = map[string][]string{"qa": {viewer.MemberID}}
		}
		record, err := createRecordForTest(repo, ctx, owner, project.ID, input, "")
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
	_, err := setWorkItemArchived(repo, ctx, owner, second.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, second.ID, archived.ID), true)
	must(t, err)

	filter := &store.RecordQueryFilter{All: []store.RecordQueryFilter{
		{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)},
		{Any: []store.RecordQueryFilter{{FieldID: "priority", Operator: "is_set"}}},
	}}
	settings := store.PanoramaViewInput{
		Name: "全景汇总", SpaceID: first.SpaceID, Visibility: "shared", Sort: "title_asc",
		Sources: []store.PanoramaViewSource{
			{ProjectID: second.ID, TypeID: "bug", Filter: filter},
			{ProjectID: first.ID, TypeID: "bug", Filter: filter},
			{ProjectID: hidden.ID, TypeID: "bug", Filter: filter},
			{ProjectID: first.ID, TypeID: "requirement"},
		},
		Columns: []store.PanoramaViewColumn{
			{ID: "impact", Name: "级别", Mappings: []store.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "bug", FieldID: "priority"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
			}},
			{ID: "review-note", Name: "审核备注", Mappings: []store.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "bug", FieldID: "evidence"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
			}},
		},
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), settings)
	must(t, err)
	query := func(actor store.Principal, input panoramafixture.ViewQueryInput) panoramafixture.ViewPage {
		t.Helper()
		page, err := queryPanoramaView(repo, ctx, actor, view.ID, input)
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
		view, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewEditInput{Revision: view.Revision, Sort: &sort})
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
	renamed := publishDefinitionFixture(t, repo, owner, second.SpaceID, secondDraft)
	secondConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), second.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, owner, second.ID, secondConfig.Revision, renamed.Revision)
	must(t, err)
	if items := query(viewer, panoramafixture.ViewQueryInput{Search: "Alpha"}).Items; len(items) != 1 || items[0].StatusName != "待处理" {
		t.Fatalf("existing status label was not read from the pinned workflow: %+v", items)
	}
	cursor := query(viewer, panoramafixture.ViewQueryInput{Limit: 1}).NextCursor
	if cursor == "" {
		t.Fatal("fixture did not produce cursor")
	}
	_, err = queryPanoramaView(repo, ctx, other, view.ID, panoramafixture.ViewQueryInput{Cursor: cursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), second.ID, viewer.MemberID))
	_, err = queryPanoramaView(repo, ctx, viewer, view.ID, panoramafixture.ViewQueryInput{Cursor: cursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if items := query(viewer, panoramafixture.ViewQueryInput{}).Items; len(items) != 3 {
		t.Fatalf("revoked source still returned records: %+v", items)
	}

	firstDraft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
	published := publishDefinitionFixture(t, repo, owner, first.SpaceID, firstDraft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), first.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, owner, first.ID, config.Revision, published.Revision)
	must(t, err)
	if items := query(viewer, panoramafixture.ViewQueryInput{}).Items; len(items) != 0 {
		t.Fatalf("newly restricted saved filter still selected a source: %+v", items)
	}
}
