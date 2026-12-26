package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTreeContextAndSiblingPaginationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "上下文和子项分页"})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "include", Key: "include", Name: "匹配", Kind: "boolean"},
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []configmodel.Option{{ID: "regular", Label: "常规"}}},
			{ID: "rank", Key: "rank", Name: "优先顺序", Kind: "number"},
			{ID: "rank-formula", Key: "rank-formula", Name: "公式顺序", Kind: "formula",
				Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "rank"}}},
			{ID: "include-formula", Key: "include-formula", Name: "公式匹配", Kind: "formula",
				Formula: &configmodel.FormulaDefinition{ResultKind: "boolean", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "include"}}},
		},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "group", Key: "group", Name: "分组", FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "include"}, {FieldID: "category"}, {FieldID: "rank"}, {FieldID: "rank-formula"},
			}},
			{ID: "work", Key: "work", Name: "工作项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "include"}, {FieldID: "include-formula"}}},
			{ID: "task", Key: "task", Name: "任务", IsTask: true, FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "include"}}},
		},
		Relations: []configmodel.Relation{
			{ID: "group-work", Name: "工作项", ReverseName: "所属分组", SourceTypeID: "group", TargetTypeID: "work", Hierarchy: true},
		},
		HierarchyTrees: []configmodel.ProjectHierarchyTree{{
			ID: "delivery", Name: "交付层级", RootTypeID: "group",
			Levels: []configmodel.ProjectHierarchyTreeLevel{
				{Kind: "hierarchy", TypeID: "work", RelationID: "group-work"},
				{Kind: "task", TypeID: "task"},
			},
		}},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	rank := map[string]json.RawMessage{"A both match": json.RawMessage("4"), "B own match": json.RawMessage("7"),
		"D no match": json.RawMessage("6")}
	create := func(kind, title string, match bool) workitemmodel.Record {
		t.Helper()
		raw, err := json.Marshal(match)
		must(t, err)
		values := map[string]json.RawMessage{"include": raw}
		if kind == "group" {
			values["category"] = json.RawMessage(`"regular"`)
			values["rank"] = rank[title]
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	link := func(root, child workitemmodel.Record) {
		t.Helper()
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID,
			workitemmodel.CreateLinkInput{RelationID: "group-work", SourceID: root.ID, TargetID: child.ID})
		must(t, err)
	}
	a := create("group", "A both match", true)
	a1 := create("work", "A1 matched child", true)
	a2 := create("work", "A2 matched child", true)
	link(a, a1)
	link(a, a2)
	b := create("group", "B own match", true)
	link(b, create("work", "B1 filtered child", false))
	c, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "group", Title: "C context", Values: map[string]json.RawMessage{
			"category": json.RawMessage(`"regular"`), "rank": json.RawMessage("9"),
		},
	}, "")
	must(t, err)
	c1 := create("work", "C1 unique-search-token", true)
	link(c, c1)
	d := create("group", "D no match", false)
	link(d, create("work", "D1 filtered child", false))
	filter := &viewsmodel.RecordQueryFilter{FieldID: "include", Operator: "eq", Value: json.RawMessage("true")}
	cols := []string{"include"}
	createView := func(name string, hide bool) viewsmodel.SavedView {
		t.Helper()
		view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
			Name: name, Visibility: "private", Mode: "tree", TypeID: "group", Filter: filter, Columns: &cols,
			GroupFieldID: "category",
			Tree: &viewsmodel.ProjectTreeViewSettings{
				TreeID: "delivery", Depth: 2, HideEmptyAncestors: hide,
				Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Filter: filter, Sort: "title_desc", Columns: &cols}},
			},
		})
		must(t, err)
		return view
	}
	showEmpty := createView("保留空父项", false)
	hideEmpty := createView("隐藏空父项", true)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, workitemquery.RecordQueryInput{ViewID: showEmpty.ID})
	requireDomainError(t, err, http.StatusBadRequest, "tree_view_query_required")
	query := func(view viewsmodel.SavedView, input viewsquery.TreeQuery) viewsquery.TreePage {
		t.Helper()
		path := "/open/v1/projects/" + project.ID + "/views/" + view.ID + "/records:query-tree"
		raw, err := viewsReader.do(ctx, admin, http.MethodPost, path, input)
		must(t, err)
		var wire struct {
			Rows []struct {
				Record map[string]json.RawMessage `json:"record"`
			} `json:"rows"`
		}
		must(t, json.Unmarshal(raw.Body.Bytes(), &wire))
		for _, row := range wire.Rows {
			if row.Record["parent"] != nil || row.Record["childCount"] != nil {
				t.Fatalf("tree row duplicated hierarchy coordinates in its work item snapshot: %s", raw.Body.Bytes())
			}
		}
		var page viewsquery.TreePage
		must(t, json.Unmarshal(raw.Body.Bytes(), &page))
		return page
	}
	assertRows := func(page viewsquery.TreePage, want ...string) {
		t.Helper()
		got := make([]string, 0, len(page.Rows))
		for _, row := range page.Rows {
			got = append(got, row.Record.ID)
			if row.ProjectID != project.ID || !row.Record.Revision.Valid() {
				t.Fatalf("unexpected row scope or embedded summary: %+v", row)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("tree rows got %v, want %v", got, want)
		}
	}
	show := query(showEmpty, viewsquery.TreeQuery{ExpandDepth: 1})
	assertRows(show, a.ID, b.ID, c.ID)
	if show.Rows[0].Context || show.Rows[0].ChildCount != 2 || !show.Rows[0].HasChildren ||
		show.Rows[1].Context || show.Rows[1].ChildCount != 0 || show.Rows[1].HasChildren ||
		!show.Rows[2].Context || show.Rows[2].ChildCount != 1 || !show.Rows[2].HasChildren {
		t.Fatalf("incorrect per-root context or count: %+v", show.Rows)
	}
	if string(show.Rows[0].Record.Values["category"]) != `"regular"` {
		t.Fatal("the root omitted its readable grouping field")
	}
	hide := query(hideEmpty, viewsquery.TreeQuery{ExpandDepth: 1})
	assertRows(hide, a.ID, c.ID)
	if hide.Rows[0].Context || !hide.Rows[1].Context {
		t.Fatalf("hiding empty ancestors removed a context row: %+v", hide.Rows)
	}
	rootFirst := query(showEmpty, viewsquery.TreeQuery{Limit: 1, ExpandDepth: 1})
	assertRows(rootFirst, a.ID)
	if rootFirst.NextCursor == "" {
		t.Fatal("root query omitted next cursor")
	}
	assertRows(query(showEmpty, viewsquery.TreeQuery{Limit: 1, ExpandDepth: 1, Cursor: rootFirst.NextCursor}), b.ID)

	firstChild := query(showEmpty, viewsquery.TreeQuery{ParentID: a.ID, ParentLevel: 1, Limit: 1})
	assertRows(firstChild, a2.ID)
	if firstChild.NextCursor == "" || firstChild.Rows[0].Level != 2 || firstChild.Rows[0].ParentID != a.ID {
		t.Fatalf("child page lost its parent scope: %+v", firstChild)
	}
	if _, grouped := firstChild.Rows[0].Record.Values["category"]; grouped {
		t.Fatal("the root grouping field appeared on a child row")
	}
	assertRows(query(showEmpty, viewsquery.TreeQuery{ParentID: c.ID, ParentLevel: 1, Limit: 1}), c1.ID)
	secondChild := query(showEmpty, viewsquery.TreeQuery{ParentID: a.ID, ParentLevel: 1, Limit: 1, Cursor: firstChild.NextCursor})
	assertRows(secondChild, a1.ID)
	if secondChild.NextCursor != "" {
		t.Fatal("last child page returned another cursor")
	}
	if _, err := viewsReader.QueryProjectViewTree(ctx, admin, project.ID, showEmpty.ID, viewsquery.TreeQuery{
		ParentID: c.ID, ParentLevel: 1, Limit: 1, Cursor: firstChild.NextCursor,
	}); err == nil {
		t.Fatal("a parent cursor could be used for a different parent")
	}
	search := query(showEmpty, viewsquery.TreeQuery{Search: "unique-search-token", ExpandDepth: 2})
	assertRows(search, c.ID, c1.ID)
	if !search.Rows[0].Context || search.Rows[1].Context {
		t.Fatalf("search did not retain only the necessary ancestor context: %+v", search.Rows)
	}

	formulaView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "公式筛选和排序", Visibility: "private", Mode: "tree", TypeID: "group", Filter: filter,
		FormulaSort: &viewsmodel.RecordFormulaSort{FieldID: "rank-formula", Direction: "desc"},
		Tree: &viewsmodel.ProjectTreeViewSettings{
			TreeID: "delivery", Depth: 2,
			Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Filter: &viewsmodel.RecordQueryFilter{
				FieldID: "include-formula", Operator: "eq", Value: json.RawMessage("true"),
			}}},
		},
	})
	must(t, err)
	formulaFirst := query(formulaView, viewsquery.TreeQuery{Limit: 1, ExpandDepth: 2})
	assertRows(formulaFirst, c.ID, c1.ID)
	if !formulaFirst.Rows[0].Context || formulaFirst.NextCursor == "" {
		t.Fatalf("the formula sort dropped an otherwise retained root: %+v", formulaFirst)
	}
	assertRows(query(formulaView, viewsquery.TreeQuery{Limit: 1, ExpandDepth: 2, Cursor: formulaFirst.NextCursor}), b.ID)
	for _, input := range []viewsquery.TreeQuery{{ExpandDepth: 2}, {Offset: new(int), Limit: 100, ExpandDepth: 2}} {
		assertRows(query(formulaView, input), c.ID, c1.ID, b.ID, a.ID, a1.ID, a2.ID)
	}

	task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "unique-task-search-token", OwnerID: a1.ID,
		Values: map[string]json.RawMessage{"include": json.RawMessage("true")},
	}, "")
	must(t, err)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "Filtered task", OwnerID: c1.ID,
		Values: map[string]json.RawMessage{"include": json.RawMessage("false")},
	}, "")
	must(t, err)
	deep, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "保留连续的任务分支", Mode: "tree", Visibility: "private", TypeID: "group", Filter: filter,
		Tree: &viewsmodel.ProjectTreeViewSettings{
			TreeID: "delivery", Depth: 3, HideEmptyAncestors: true,
			Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Filter: filter}, {Level: 3, Filter: filter}},
		},
	})
	must(t, err)
	withTasks := query(deep, viewsquery.TreeQuery{ExpandDepth: 3})
	assertRows(withTasks, a.ID, a1.ID, task.ID)
	if withTasks.Rows[0].ChildCount != 2 || withTasks.Rows[2].Level != 3 || withTasks.Rows[2].ParentID != a1.ID {
		t.Fatalf("direct matches and retained task branch were conflated: %+v", withTasks.Rows)
	}
	window := func(view viewsmodel.SavedView, offset, limit, depth int, toggled ...string) viewsquery.TreePage {
		t.Helper()
		page := query(view, viewsquery.TreeQuery{Offset: &offset, Limit: limit, ExpandDepth: depth, ToggledIDs: toggled})
		if page.Total == nil || page.LayoutRevision == "" || page.NextCursor != "" || page.Truncated {
			t.Fatalf("a window lacks its layout: %+v", page)
		}
		return page
	}
	all := window(showEmpty, 0, 100, 2)
	assertRows(all, a.ID, a2.ID, a1.ID, b.ID, c.ID, c1.ID)
	paged := query(showEmpty, viewsquery.TreeQuery{ExpandDepth: 2})
	for i, want := range [][2]int{{1, 3}, {1, 2}, {2, 2}, {2, 3}, {3, 3}, {1, 1}} {
		row, same := all.Rows[i], paged.Rows[i]
		if row.PosInSet != want[0] || row.SetSize != want[1] {
			t.Errorf("row %d is %d of %d, want %v", i, row.PosInSet, row.SetSize, want)
		}
		if row.Level != same.Level || row.ParentID != same.ParentID || row.ChildCount != same.ChildCount || row.HasChildren != same.HasChildren ||
			row.Context != same.Context || row.Record.Revision != same.Record.Revision || row.Record.StatusName == "" || same.Record.StatusName == "" {
			t.Errorf("row %d differs from the paged tree: %+v, want %+v", i, row, same)
		}
	}
	part := window(showEmpty, 2, 2, 2)
	assertRows(part, a1.ID, b.ID)
	if *part.Total != 6 || part.LayoutRevision != all.LayoutRevision {
		t.Fatalf("two windows of one layout disagree: %+v", part)
	}
	closed := window(showEmpty, 0, 100, 2, a.ID)
	assertRows(closed, a.ID, b.ID, c.ID, c1.ID)
	if closed.LayoutRevision == all.LayoutRevision || !closed.Rows[0].HasChildren {
		t.Fatalf("closing a branch kept the layout or lost its children: %+v", closed)
	}
	assertRows(window(showEmpty, 0, 100, 1, c.ID, b.ID), a.ID, b.ID, c.ID, c1.ID)
	assertRows(window(showEmpty, 9, 100, 1))
	assertRows(window(deep, 0, 100, 3), a.ID, a1.ID, task.ID)
	assertRows(window(deep, 0, 100, 3, a1.ID), a.ID, a1.ID)
	assertRows(window(deep, 0, 100, 1, a.ID, a1.ID), a.ID, a1.ID, task.ID)
	for id, want := range map[string]int64{a.ID: 0, a2.ID: 1, c1.ID: 5} {
		page := query(showEmpty, viewsquery.TreeQuery{PositionOf: id, Limit: 1, ExpandDepth: 2})
		if assertRows(page, a.ID); page.Position == nil || *page.Position != want {
			t.Errorf("the position is %v, want %d", page.Position, want)
		}
	}
	if page := query(showEmpty, viewsquery.TreeQuery{PositionOf: a2.ID, ExpandDepth: 1}); page.Position != nil {
		t.Errorf("a hidden row has the position %d", *page.Position)
	}
	for name, input := range map[string]viewsquery.TreeQuery{
		"cursor":         {Offset: new(int), Cursor: rootFirst.NextCursor},
		"parent":         {Offset: new(int), ParentID: a.ID, ParentLevel: 1},
		"only toggled":   {ToggledIDs: []string{a.ID}},
		"unknown format": {Offset: new(int), ToggledIDs: []string{"a"}},
	} {
		_, err := viewsReader.QueryProjectViewTree(ctx, admin, project.ID, showEmpty.ID, input)
		if err == nil {
			t.Errorf("%s: the window was accepted", name)
		}
	}

	taskSearch := query(deep, viewsquery.TreeQuery{Search: "unique-task-search-token", ExpandDepth: 1})
	assertRows(taskSearch, a.ID)
	if !taskSearch.Rows[0].Context || taskSearch.Rows[0].ChildCount != 0 || !taskSearch.Rows[0].HasChildren {
		t.Fatalf("a deeper match disappeared from the shallow initial page: %+v", taskSearch.Rows)
	}
}

func TestProjectTreeBatchExpansionIsBoundedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "受限批量展开"})
	must(t, err)
	definition := viewFixtureHierarchyDefinition()
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	root, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "宽层级根项"}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `WITH added AS (
		INSERT INTO records (tenant_id,project_id,id,type_id,title,status,config_revision,flow_key)
		SELECT tenant_id,project_id,('019232bc-0080-7000-8043-'||lpad(to_hex(number),12,'0'))::uuid,
			type_id, '子项 '||lpad(number::text,4,'0'), status,config_revision,flow_key
		FROM records CROSS JOIN generate_series(1,2050) number
		WHERE (tenant_id,project_id,id)=($1,$2,$3)
		RETURNING tenant_id,project_id,id,type_id
	)
	INSERT INTO record_links(tenant_id,project_id,relation_id,source_type_id,target_type_id,source_id,target_id,hierarchy)
	SELECT tenant_id,project_id,'sub-issue',type_id,type_id,$3,id,true FROM added`, admin.TenantID, project.ID, root.ID)
	must(t, err)
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "批量展开", Mode: "tree", Visibility: "private", TypeID: "issue",
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	expanded, err := viewsReader.QueryProjectViewTree(ctx, admin, project.ID, view.ID, viewsquery.TreeQuery{ExpandDepth: 2})
	must(t, err)
	if len(expanded.Rows) < 2 || len(expanded.Rows) > 2000 || !expanded.Truncated || expanded.NextCursor != "" {
		t.Fatalf("invalid capped batch: rows=%d truncated=%t rootCursor=%q", len(expanded.Rows), expanded.Truncated, expanded.NextCursor)
	}
	top := expanded.Rows[0]
	if top.Record.ID != root.ID || top.ChildCount != 2050 || top.ChildCursor == "" {
		t.Fatalf("root lost the unreturned sibling scope: %+v", top)
	}
	lastReturned := expanded.Rows[len(expanded.Rows)-1]
	more, err := viewsReader.QueryProjectViewTree(ctx, admin, project.ID, view.ID, viewsquery.TreeQuery{
		ParentID: root.ID, ParentLevel: 1, Limit: 1, Cursor: top.ChildCursor,
	})
	must(t, err)
	if len(more.Rows) != 1 || more.Rows[0].Record.Title <= lastReturned.Record.Title || more.Rows[0].ParentID != root.ID {
		t.Fatalf("truncated batch lost its exact continuation: last=%+v next=%+v", lastReturned, more.Rows)
	}
	offset := 2040
	end, err := viewsReader.QueryProjectViewTree(ctx, admin, project.ID, view.ID, viewsquery.TreeQuery{Offset: &offset, Limit: 100, ExpandDepth: 2})
	must(t, err)
	if len(end.Rows) != 11 || end.Total == nil || *end.Total != 2051 || end.Rows[10].PosInSet != 2050 || end.Rows[10].SetSize != 2050 ||
		end.Rows[10].Record.Title <= lastReturned.Record.Title {
		t.Fatalf("a window cannot reach the end of a wide branch: %d rows of %v", len(end.Rows), end.Total)
	}
}
