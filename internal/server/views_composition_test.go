package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestChartPreviewAndDimensionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	reader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	author := definitionActorForAPITest(t, admin)
	owner := viewsActorForAPITest(t, admin)
	caller := viewFixtureMetricCaller(t, admin)
	space, err := repo.Definition.CreateSpace(ctx, author, "维度分组")
	must(t, err)

	column := func(id string) viewsmodel.PanoramaMetricDimension {
		return viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: id}
	}
	property := func(name string) viewsmodel.PanoramaMetricDimension {
		return viewsmodel.PanoramaMetricDimension{Kind: "property", Property: name}
	}
	query := viewsmodel.PanoramaMetricQueryInput{
		Dimensions: []viewsmodel.PanoramaMetricDimension{property("assignee"), column("reviewers"), column("labels"), column("tags")},
		Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "items", Operation: "count"}, {ID: "amount", Operation: "sum", ColumnID: "cost"}},
	}
	display := viewsmodel.MetricChartDisplay{Type: "pivot", Pivot: &viewsmodel.MetricChartPivot{
		RowDimensions: []int{0, 1}, ColumnDimensions: []int{2, 3},
	}}
	issue := configmodel.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"qa"},
		WorkflowIDs: []string{"process"}, DefaultWorkflowID: "process"}
	fields := []configmodel.ProjectField{
		{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"},
		{ID: "reviewers", Key: "reviewers", Name: "评审人", Kind: "multi_member"},
		{ID: "labels", Key: "labels", Name: "选项", Kind: "multi_select", Options: []configmodel.Option{{ID: "east", Label: "East"}, {ID: "west", Label: "West"}}},
		{ID: "tags", Key: "tags", Name: "标签", Kind: "tags"},
		{ID: "cost", Key: "cost", Name: "金额", Kind: "number"},
		{ID: "internal-tags", Key: "internal-tags", Name: "受限标签", Kind: "tags"},
	}
	for _, f := range fields {
		binding := configmodel.ProjectFieldBinding{FieldID: f.ID}
		if f.ID == "internal-tags" {
			binding.ReadRoleIDs = []string{"qa"}
		}
		issue.FieldBindings = append(issue.FieldBindings, binding)
	}
	def := configmodel.ProjectDefinition{
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "质量"}},
		Fields: fields,
		Types: []configmodel.ProjectWorkItemType{issue, {ID: "release", Key: "release", Name: "发布",
			DetailMetricCharts: []configmodel.ProjectDetailMetricChart{{
				Key: "issues", Name: "关联事项", Source: configmodel.ProjectDetailMetricSource{Kind: "relation", RelationID: "includes", Direction: "forward"},
				Query: query, Display: display,
			}},
		}},
		Relations: []configmodel.Relation{{ID: "includes", Name: "包含", ReverseName: "发布于", SourceTypeID: "release", TargetTypeID: "issue"}},
		Workflows: []configmodel.ProjectWorkflow{{ID: "process", Key: "process", Name: "事项流程", InitialStatusID: "open",
			Statuses:    []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}},
		}},
	}
	project, err := createDefinedProject(ctx, repo.Definition, author, configmodel.CreateProjectInput{Name: "维度验收", SpaceID: space.ID}, def)
	must(t, err)
	for id, role := range map[string]string{editor.MemberID: "editor", viewer.MemberID: "viewer", "zhou": "editor"} {
		_, err = repo.Definition.SetProjectMember(ctx, author, project.ID, id, role)
		must(t, err)
	}
	access := &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{
		{MemberID: editor.MemberID, Role: "collaborator"}, {MemberID: viewer.MemberID, Role: "viewer"},
	}}
	view, err := repo.Views.CreateView(ctx, owner, project.ID, viewsmodel.ViewInput{
		Name: "事项统计", Visibility: "shared", Mode: "metrics", TypeID: "issue", Access: access,
	})
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, owner, viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{Name: "事项看板", Access: access})
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		return item
	}
	first := create(workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "组合 A", AssigneeIDs: []string{"lin", "zhou"},
		Values: map[string]json.RawMessage{"contact": json.RawMessage(`"zhou"`), "reviewers": json.RawMessage(`["lin","zhou"]`),
			"labels": json.RawMessage(`["east","west"]`), "tags": json.RawMessage(`["Blue","Red"]`), "cost": json.RawMessage("5")}})
	second := create(workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "组合 B", AssigneeIDs: []string{"lin"},
		Values: map[string]json.RawMessage{"reviewers": json.RawMessage(`["zhou"]`),
			"labels": json.RawMessage(`["east"]`), "tags": json.RawMessage(`["Blue"]`), "cost": json.RawMessage("7")}})
	missing := create(workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "组合 C"})
	anchor := create(workitemmodel.CreateWorkItemInput{TypeID: "release", Title: "发布 A"})
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "includes", SourceID: anchor.ID, TargetID: first.ID})
	must(t, err)

	// A repeated element must not multiply any measure or drilldown row.
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=attributes || '{"tags":["Blue","Red","Blue"],"labels":["east","west","east"]}'::jsonb
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, first.ID)
	must(t, err)
	projectPath := "/open/v1/projects/" + project.ID + "/views/" + view.ID + "/charts:preview"
	boardPath := "/open/v1/metric-boards/" + board.ID + "/charts:preview"
	input := viewsmodel.MetricChartInput{Name: "分组", Query: query, Display: display, UpdateMode: "snapshot"}
	boardInput := viewsmodel.MetricBoardChartInput{MetricChartInput: input,
		Source: viewsmodel.MetricBoardChartSource{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID},
		Layout: json.RawMessage(`{"x":1}`)}
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "图表读取应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	state := func() [9]int {
		t.Helper()
		var counts [9]int
		must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM metric_charts),(SELECT count(*) FROM metric_chart_snapshot_streams),
			(SELECT count(*) FROM metric_chart_snapshots),(SELECT count(*) FROM audit_events),(SELECT count(*) FROM event_outbox),
			(SELECT count(*) FROM space_audit_events),(SELECT count(*) FROM space_event_outbox),(SELECT count(*) FROM background_job_leases),
			(SELECT count(*) FROM idempotency_keys)`).
			Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6], &counts[7], &counts[8]))
		return counts
	}
	post := func(t *testing.T, actor testworld.Actor, path string, body any, status int) []byte {
		t.Helper()
		rec, err := reader.do(ctx, actor, http.MethodPost, path, body)
		if rec == nil || rec.Code != status {
			t.Fatalf("preview %s wanted %d, got %v", path, status, err)
		}
		raw := rec.Body.Bytes()
		if status == http.StatusOK && (rec.Header().Get("Location") != "" || bytes.Contains(raw, []byte(`"chartRevision"`)) || bytes.Contains(raw, []byte(`"snapshot"`))) {
			t.Fatal("preview returned persisted chart metadata")
		}
		return raw
	}
	before := state()
	t.Run("access and validation", func(t *testing.T) {
		outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
		for path, body := range map[string]any{projectPath: input, boardPath: boardInput} {
			post(t, outsider, path, body, http.StatusNotFound)
			post(t, admin, path, map[string]string{"name": string(bytes.Repeat([]byte("a"), 1<<18))}, http.StatusRequestEntityTooLarge)
			post(t, viewer, path, body, http.StatusForbidden)
			post(t, app, path, body, http.StatusForbidden)
			post(t, editor, path, body, http.StatusOK)
		}
		for _, bad := range []viewsmodel.MetricChartInput{
			{Name: "wrong display", Query: query, Display: viewsmodel.MetricChartDisplay{Type: "indicator"}},
			{Name: "period on list", Query: viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "tags", Granularity: "month"}}, Measures: query.Measures}, Display: viewsmodel.MetricChartDisplay{Type: "table"}},
			{Name: "revision", Query: query, Display: display, Revision: 1},
			{Name: "rebind", Query: query, Display: display, RebindFields: true},
			{Name: "period", Query: viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "property", Property: "type", Granularity: "day"}}, Measures: query.Measures}, Display: viewsmodel.MetricChartDisplay{Type: "table"}},
		} {
			post(t, admin, projectPath, bad, http.StatusBadRequest)
			invalid := boardInput
			invalid.MetricChartInput = bad
			post(t, admin, boardPath, invalid, http.StatusBadRequest)
		}
		hidden := input
		hidden.Query.Dimensions = []viewsmodel.PanoramaMetricDimension{column("internal-tags")}
		hidden.Display = viewsmodel.MetricChartDisplay{Type: "table"}
		post(t, editor, projectPath, hidden, http.StatusBadRequest)
		denied := boardInput
		denied.MetricChartInput = hidden
		post(t, editor, boardPath, denied, http.StatusBadRequest)
		denied = boardInput
		denied.Source = viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: "absent"}
		post(t, admin, boardPath, denied, http.StatusConflict)
		invalidLayout := boardInput
		oversized, err := json.Marshal(map[string]string{"value": string(bytes.Repeat([]byte("a"), 8193))})
		must(t, err)
		invalidLayout.Layout = oversized
		if raw := post(t, admin, boardPath, invalidLayout, http.StatusBadRequest); !bytes.Contains(raw, []byte("invalid_metric_chart_layout")) {
			t.Fatal("oversized layout did not use the creation limit")
		}
		invalidLayout.Layout = json.RawMessage(`[]`)
		post(t, admin, boardPath, invalidLayout, http.StatusBadRequest)
	})

	var preview metricsfixture.ProjectViewMetricResult
	must(t, json.Unmarshal(post(t, admin, projectPath, input, http.StatusOK), &preview))
	var boardPreview metricsfixture.MetricBoardChartResult
	must(t, json.Unmarshal(post(t, admin, boardPath, boardInput, http.StatusOK), &boardPreview))
	var collaborator metricsfixture.MetricBoardChartResult
	must(t, json.Unmarshal(post(t, editor, boardPath, boardInput, http.StatusOK), &collaborator))
	if collaborator.SourceRevision == boardPreview.SourceRevision || !collaborator.PermissionFiltered {
		t.Fatal("preview did not scope its source to the collaborator")
	}
	var repeated metricsfixture.MetricBoardChartResult
	must(t, json.Unmarshal(post(t, admin, boardPath, boardInput, http.StatusOK), &repeated))
	if preview.ViewRevision == "" || preview.Pivot == nil || len(preview.Pivot.Cells) != 17 ||
		boardPreview.BoardRevision != board.Revision || boardPreview.SourceRevision == "" ||
		!reflect.DeepEqual(boardPreview, repeated) || !reflect.DeepEqual(preview.Buckets, boardPreview.Buckets) {
		t.Fatal("preview did not preserve current source state, pivot or buckets")
	}
	changed := boardInput
	changed.Name = "另一提案"
	must(t, json.Unmarshal(post(t, admin, boardPath, changed, http.StatusOK), &repeated))
	if repeated.SourceRevision == boardPreview.SourceRevision {
		t.Fatal("different proposals shared a source revision")
	}
	if after := state(); before != after {
		t.Fatalf("preview wrote data: %v -> %v", before, after)
	}

	live := input
	live.UpdateMode = "live"
	chart, err := repo.Views.CreateProjectViewMetricChart(ctx, owner, project.ID, view.ID, live)
	must(t, err)
	result, err := repo.Metrics.QueryProjectViewMetricChart(ctx, caller, project.ID, view.ID, chart.ID)
	must(t, err)
	if len(result.Buckets) != 17 || !reflect.DeepEqual(preview.Buckets, result.Buckets) || !reflect.DeepEqual(result.Pivot, preview.Pivot) {
		t.Fatal("saved project query differs from preview")
	}
	sharedKey := `["lin","zhou","East","Blue"]`
	var shared []*string
	seen := map[string]bool{}
	for _, bucket := range result.Buckets {
		raw, err := json.Marshal(bucket.Keys)
		must(t, err)
		key := string(raw)
		if seen[key] {
			t.Fatalf("duplicate bucket %s", key)
		}
		seen[key] = true
		ids := []string{first.ID}
		switch key {
		case sharedKey:
			shared = bucket.Keys
			ids = append(ids, second.ID)
			if sum := bucket.Values["amount"]; sum == nil || *sum != "12" {
				t.Fatal("shared sum counted a repeated value")
			}
		case `[null,null,null,null]`:
			ids = []string{missing.ID}
		default:
			for i, allowed := range [][]string{{"lin", "zhou"}, {"lin", "zhou"}, {"East", "West"}, {"Blue", "Red"}} {
				if bucket.Keys[i] == nil || !slices.Contains(allowed, *bucket.Keys[i]) {
					t.Fatalf("unexpected key %s", key)
				}
			}
		}
		if count := bucket.Values["items"]; count == nil || *count != strconv.Itoa(len(ids)) || bucket.RowCount != int64(len(ids)) {
			t.Fatalf("wrong contributors for %s", key)
		}
		drill := metricsfixture.ProjectViewMetricDrilldownInput{Keys: bucket.Keys, MeasureID: "items", ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision, Limit: 1}
		for i := 0; i < len(ids); i++ {
			page, err := repo.Metrics.DrilldownProjectViewMetricChart(ctx, caller, project.ID, view.ID, chart.ID, drill)
			must(t, err)
			if len(page.Items) != 1 || !slices.Contains(ids, page.Items[0].Record.ID) || (page.NextCursor != "") != (i+1 < len(ids)) {
				t.Fatalf("drilldown did not match %s", key)
			}
			ids[slices.Index(ids, page.Items[0].Record.ID)] = ""
			drill.Cursor = page.NextCursor
		}
	}
	if shared == nil || !seen[`[null,null,null,null]`] {
		t.Fatal("missing shared or null tuple")
	}

	boardInput.UpdateMode = "live"
	savedBoard, err := repo.Views.CreateMetricBoardChart(ctx, owner, board.ID, boardInput)
	must(t, err)
	boardResult, err := repo.Metrics.QueryMetricBoardChart(ctx, caller, board.ID, savedBoard.ID)
	must(t, err)
	if !reflect.DeepEqual(boardResult.Buckets, boardPreview.Buckets) || !reflect.DeepEqual(boardResult.Pivot, boardPreview.Pivot) {
		t.Fatal("saved board query differs from preview")
	}
	boardPage, err := repo.Metrics.DrilldownMetricBoardChart(ctx, caller, board.ID, savedBoard.ID, metricsfixture.MetricBoardChartDrilldownInput{
		Keys: shared, MeasureID: "amount", BoardRevision: boardResult.BoardRevision, ChartRevision: boardResult.ChartRevision, SourceRevision: boardResult.SourceRevision,
	})
	must(t, err)
	if len(boardPage.Items) != 2 {
		t.Fatal("board amount should have two contributors")
	}

	t.Run("fixed membership and board filters", func(t *testing.T) {
		pins := []string{second.ID, missing.ID}
		fixed, err := repo.Views.CreateView(ctx, owner, project.ID, viewsmodel.ViewInput{
			Name: "选定事项", Visibility: "private", Mode: "metrics", TypeID: "issue", Scope: "fixed", RecordIDs: &pins,
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "cost", Operator: "gte", Value: json.RawMessage("1")},
		})
		must(t, err)
		path := "/open/v1/projects/" + project.ID + "/views/" + fixed.ID + "/charts:preview"
		post(t, editor, path, input, http.StatusNotFound)
		var selected metricsfixture.ProjectViewMetricResult
		must(t, json.Unmarshal(post(t, admin, path, input, http.StatusOK), &selected))
		if len(selected.Buckets) != 1 || selected.Buckets[0].RowCount != 1 || selected.Buckets[0].Values["amount"] == nil || *selected.Buckets[0].Values["amount"] != "7" {
			t.Fatal("preview failed to combine the fixed set and saved criteria")
		}
		filtered, err := repo.Views.CreateMetricBoard(ctx, owner, viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{
			Name: "按负责人筛选", Filters: viewsmodel.MetricBoardFilters{AssigneeMemberIDs: []string{"zhou"}},
		})
		must(t, err)
		proposal := boardInput
		proposal.Source.ViewID = fixed.ID
		post(t, editor, boardPath, proposal, http.StatusConflict)
		var intersection metricsfixture.MetricBoardChartResult
		must(t, json.Unmarshal(post(t, admin, "/open/v1/metric-boards/"+filtered.ID+"/charts:preview", proposal, http.StatusOK), &intersection))
		if len(intersection.Buckets) != 0 {
			t.Fatal("preview included items outside the board filter or the fixed source")
		}
	})

	t.Run("detail relation", func(t *testing.T) {
		details, err := repo.Metrics.RecordDetailMetricCharts(ctx, caller, project.ID, anchor.ID)
		must(t, err)
		if len(details) != 1 || !details[0].Available {
			t.Fatal("detail chart not available")
		}
		detail, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, caller, project.ID, anchor.ID, details[0].ID)
		must(t, err)
		if len(detail.Buckets) != 16 || detail.Pivot == nil || len(detail.Pivot.Cells) != 16 {
			t.Fatal("detail chart did not restrict the relation before expansion")
		}
		detailPage, err := repo.Metrics.DrilldownRecordDetailMetricChart(ctx, caller, project.ID, anchor.ID, details[0].ID, metricsfixture.RecordDetailMetricChartDrilldownInput{
			Keys: shared, MeasureID: "items", DefinitionRevision: detail.DefinitionRevision, RecordRevision: detail.RecordRevision, ChartRevision: detail.ChartRevision,
		})
		must(t, err)
		if len(detailPage.Items) != 1 || detailPage.Items[0].Record.ID != first.ID {
			t.Fatal("detail drilldown escaped the relation")
		}

	})

	t.Run("mapped sources and property keys", func(t *testing.T) {
		sources := []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "issue"}}
		var columns []viewsmodel.PanoramaViewColumn
		for _, f := range fields {
			if f.ID == "internal-tags" {
				continue
			}
			columns = append(columns, viewsmodel.PanoramaViewColumn{ID: f.ID, Name: f.Name,
				Mappings: []viewsmodel.PanoramaViewColumnMapping{{ProjectID: project.ID, TypeID: "issue", FieldID: f.ID}}})
		}
		panorama, err := repo.Views.CreatePanoramaView(ctx, owner, viewsmodel.PanoramaViewInput{
			Name: "事项全景", Visibility: "private", SpaceID: space.ID, Sources: sources, Columns: columns,
		})
		must(t, err)
		flat, err := repo.Metrics.QueryPanoramaMetrics(ctx, caller, panorama.ID, query)
		must(t, err)
		if !reflect.DeepEqual(flat.Buckets, result.Buckets) {
			t.Fatal("mapped columns changed tuple grouping")
		}
		for _, source := range []viewsmodel.MetricBoardChartSource{
			{Kind: "cross_project", Sources: sources, Columns: columns},
			{Kind: "panorama_view", ViewID: panorama.ID},
		} {
			mapped := boardInput
			mapped.Source = source
			var mappedResult metricsfixture.MetricBoardChartResult
			must(t, json.Unmarshal(post(t, admin, boardPath, mapped, http.StatusOK), &mappedResult))
			if !reflect.DeepEqual(mappedResult.Buckets, flat.Buckets) {
				t.Fatalf("mapped %s preview diverged", source.Kind)
			}
		}
		properties := query
		properties.Dimensions = []viewsmodel.PanoramaMetricDimension{property("status"), property("statusCategory"), property("type"), column("contact")}
		grouped, err := repo.Metrics.QueryPanoramaMetrics(ctx, caller, panorama.ID, properties)
		must(t, err)
		rec, err := reader.do(ctx, admin, http.MethodPost, "/open/v1/panorama-views/"+panorama.ID+"/metrics:query", properties)
		must(t, err)
		var httpResult metricsfixture.PanoramaMetricResult
		must(t, json.Unmarshal(rec.Body.Bytes(), &httpResult))
		if !reflect.DeepEqual(httpResult.Buckets, grouped.Buckets) {
			t.Fatal("HTTP changed work item property keys")
		}
		if len(grouped.Buckets) != 2 {
			t.Fatalf("unexpected property buckets %v", grouped.Buckets)
		}
		for _, bucket := range grouped.Buckets {
			key, err := json.Marshal(bucket.Keys)
			must(t, err)
			if string(key) != `["open","todo","issue","zhou"]` && string(key) != `["open","todo","issue",null]` {
				t.Fatalf("wrong pinned status, type or member key %s", key)
			}
			page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, caller, panorama.ID, metricsfixture.PanoramaMetricDrilldownInput{
				Query: &properties, Keys: bucket.Keys, MeasureID: "items", ViewRevision: grouped.ViewRevision,
			})
			must(t, err)
			if int64(len(page.Items)) != bucket.RowCount {
				t.Fatal("property drilldown differs from aggregate")
			}
		}
	})

	t.Run("current and historical key visibility", func(t *testing.T) {
		proposal := input
		proposal.Name = "快照分组"
		snapChart, err := repo.Views.CreateProjectViewMetricChart(ctx, owner, project.ID, view.ID, proposal)
		must(t, err)
		ref := viewsmodel.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: snapChart.ID}
		snapshot, err := repo.Views.RefreshMetricChartSnapshot(ctx, owner, viewsmodel.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: snapChart.Revision})
		must(t, err)
		if !snapshot.Available || snapshot.Result == nil || !reflect.DeepEqual(snapshot.Result.Buckets, preview.Buckets) || snapshot.Result.Pivot == nil {
			t.Fatal("snapshot lost expanded tuples or pivot")
		}
		// A concurrent option edit must not block preview or expose uncommitted labels.
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `UPDATE field_options SET label='East renamed' WHERE (tenant_id,project_id,type_id,field_id,id)=($1,$2,'issue','labels','east')`, admin.TenantID, project.ID)
		must(t, err)
		var during metricsfixture.ProjectViewMetricResult
		must(t, json.Unmarshal(post(t, admin, projectPath, proposal, http.StatusOK), &during))
		if !reflect.DeepEqual(during.Buckets, preview.Buckets) {
			t.Fatal("preview observed uncommitted option names")
		}
		must(t, tx.Commit())
		raw := post(t, admin, projectPath, proposal, http.StatusOK)
		if !bytes.Contains(raw, []byte(`"East renamed"`)) || bytes.Contains(raw, []byte(`"East"`)) {
			t.Fatal("preview reused stale option names")
		}
		revoked, err := repo.Metrics.MetricChartSnapshot(ctx, caller, snapshot.ID)
		must(t, err)
		if revoked.Available || revoked.Result != nil {
			t.Fatal("historical labels escaped current option access")
		}

		current, err := repo.Views.RefreshMetricChartSnapshot(ctx, owner, viewsmodel.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: snapChart.Revision})
		must(t, err)
		read, err := repo.Metrics.MetricChartSnapshot(ctx, caller, current.ID)
		must(t, err)
		if !read.Available || read.Result == nil {
			t.Fatal("current member and option evidence should be readable")
		}
		fresh, err := repo.Metrics.QueryProjectViewMetricChart(ctx, caller, project.ID, view.ID, chart.ID)
		must(t, err)
		drill := metricsfixture.ProjectViewMetricDrilldownInput{MeasureID: "items", Limit: 1, ChartRevision: fresh.ChartRevision, ViewRevision: fresh.ViewRevision}
		for _, bucket := range fresh.Buckets {
			if bucket.RowCount == 2 {
				drill.Keys = bucket.Keys
			}
		}
		page, err := repo.Metrics.DrilldownProjectViewMetricChart(ctx, caller, project.ID, view.ID, chart.ID, drill)
		must(t, err)
		if page.NextCursor == "" {
			t.Fatal("expected a second contributor")
		}
		drill.Cursor = page.NextCursor
		_, err = db.ExecContext(ctx, `UPDATE tenant_members SET disabled_at=now() WHERE (tenant_id,id)=($1,'zhou')`, admin.TenantID)
		must(t, err)
		if bytes.Contains(post(t, admin, boardPath, boardInput, http.StatusOK), []byte(`"zhou"`)) {
			t.Fatal("inactive member exposed by assignee or member column")
		}
		_, err = repo.Metrics.DrilldownProjectViewMetricChart(ctx, caller, project.ID, view.ID, chart.ID, drill)
		requireMetricSnapshotError(t, err, http.StatusConflict, "stale_query_cursor")
		read, err = repo.Metrics.MetricChartSnapshot(ctx, caller, current.ID)
		must(t, err)
		if read.Available || read.Result != nil {
			t.Fatal("inactive member exposed in historical buckets")
		}
	})
}

func TestSavedScheduleZoomOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "时间刻度"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, viewFixtureHierarchyDefinition())
	must(t, err)
	reader := newTestViewsReader(t, db, repo)
	owner := viewsActorForAPITest(t, admin)
	for _, zoom := range []string{"two_months", "half_year"} {
		view, err := repo.Views.CreateView(ctx, owner, project.ID, viewsmodel.ViewInput{
			Name: zoom, Mode: "list", Visibility: "shared", TypeID: "issue", Schedule: &viewsmodel.ProjectViewScheduleSettings{Zoom: zoom},
		})
		must(t, err)
		item, err := reader.View(ctx, admin, project.ID, view.ID)
		must(t, err)
		if item.Schedule == nil || item.Schedule.Zoom != zoom || item.Stale {
			t.Fatalf("stored zoom %s did not round trip", zoom)
		}
		next := "half_year"
		if next == zoom {
			next = "two_months"
		}
		edit := item.ViewInput
		edit.Schedule = &viewsmodel.ProjectViewScheduleSettings{Zoom: next}
		_, err = repo.Views.UpdateView(ctx, owner, project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: item.SettingsRevision})
		must(t, err)
		updated, err := reader.View(ctx, admin, project.ID, view.ID)
		must(t, err)
		if updated.Schedule == nil || updated.Schedule.Zoom != next || updated.Stale {
			t.Fatalf("updated zoom %s did not round trip", next)
		}
		_, err = db.ExecContext(ctx, `UPDATE project_views SET settings=jsonb_set(settings,'{schedule,zoom}','"hour"') WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, view.ID)
		if err == nil {
			t.Fatal("invalid zoom bypassed storage constraint")
		}
	}

	tree, err := repo.Views.CreateView(ctx, owner, project.ID, viewsmodel.ViewInput{
		Name: "层级计划", TypeID: "issue", Visibility: "shared", Mode: "tree",
		Tree:     &viewsmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
		Schedule: &viewsmodel.ProjectViewScheduleSettings{Zoom: "half_year"},
	})
	must(t, err)
	_, err = reader.do(ctx, admin, http.MethodPost, "/open/v1/projects/"+project.ID+"/views/"+tree.ID+"/charts:preview", viewsmodel.MetricChartInput{
		Name: "分组", Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "items", Operation: "count"}}},
		Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
	})
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
}
