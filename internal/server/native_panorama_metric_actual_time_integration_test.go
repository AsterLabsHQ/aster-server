package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaMetricActualTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	contributor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "工时数据汇总", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "实际工时全景")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, reader.MemberID, "member")
	must(t, err)
	const alternateFlow = "changed-time-flow"
	openSummary := &configmodel.WorkItemActionPolicy{TeamWorkTime: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	adminSummary := &configmodel.WorkItemActionPolicy{TeamWorkTime: &configmodel.WorkItemActionRule{}}
	newSource := func(name string, policy *configmodel.WorkItemActionPolicy) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		definition := projectfixture.NodeFlowDefinition()
		definition.Roles[0].Multiple = true
		definition.Types[0].ActionPolicy = policy
		definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
		alternate := definition.Workflows[0]
		alternate.ID, alternate.Key, alternate.Name = alternateFlow, alternateFlow, "另一工时流程"
		definition.Workflows = append(definition.Workflows, alternate)
		definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, alternate.ID)
		definition.Types = append(definition.Types,
			configmodel.ProjectWorkItemType{ID: "measure-task", Key: "measure-task", Name: "工时任务", IsTask: true, ActionPolicy: openSummary},
			configmodel.ProjectWorkItemType{ID: "hidden-task-time", Key: "hidden-task-time", Name: "未开启统计的任务", IsTask: true},
			configmodel.ProjectWorkItemType{ID: "internal-task", Key: "internal-task", Name: "内部任务", IsTask: true, Visibility: "participants", ActionPolicy: openSummary})
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, contributor.MemberID, "editor")
		must(t, err)
		return project
	}
	first, second := newSource("授权节点来源", openSummary), newSource("仅管理员节点来源", adminSummary)
	createParent := func(project definitionmodel.Project, title string, estimate int) workitemmodel.Record {
		t.Helper()
		parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID, contributor.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{
				NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-11", EstimateMinutes: &estimate},
			}}},
		})
		must(t, err)
		return parent
	}
	primary := createParent(first, "工时统计 A", 120)
	additional := createParent(first, "工时统计 B", 60)
	private := createParent(second, "工时统计 C", 80)
	excluded := createParent(first, "固定清单外", 700)
	createChild := func(project definitionmodel.Project, parent workitemmodel.Record, kind string) workitemmodel.Record {
		t.Helper()
		child, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: kind, OwnerID: parent.ID}, "")
		must(t, err)
		return child
	}
	firstChild := createChild(first, primary, "measure-task")
	noGrant := createChild(first, primary, "hidden-task-time")
	internal := createChild(first, primary, "internal-task")
	secondChild := createChild(second, private, "measure-task")
	const workDate = "2026-12-08"
	const privateNote = "sensitive-note-must-remain-private"
	logAs := func(actor testworld.Actor, project definitionmodel.Project, record workitemmodel.Record, nodeID, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		entry, err := repo.Planning.CreateWorkTimeEntry(ctx, identityTestSubject(t, actor), actor.RequestID, project.ID, record.ID, planningfixture.CreateWorkTimeEntryInput{
			NodeID: nodeID, WorkDate: date, Minutes: minutes, Description: privateNote,
		}, key)
		must(t, err)
		return entry
	}
	logTime := func(project definitionmodel.Project, record workitemmodel.Record, nodeID, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		return logAs(admin, project, record, nodeID, date, minutes, key)
	}
	primaryEntry := logAs(contributor, first, primary, "intake", workDate, 35, "primary-entry")
	logAs(contributor, first, primary, "intake", workDate, 5, "primary-additional-entry")
	logTime(first, primary, "intake", workDate, 10, "primary-second-entry")
	logTime(first, additional, "intake", workDate, 20, "other-entry")
	logTime(second, private, "intake", workDate, 200, "no-node-grant")
	logTime(first, excluded, "intake", workDate, 700, "outside-view")
	logTime(first, primary, "build", workDate, 500, "restricted-node")
	logTime(first, primary, "intake", "2026-12-09", 30, "outside-date")
	voided := logTime(first, primary, "intake", workDate, 400, "voided-entry")
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, identityTestSubject(t, admin), admin.RequestID, first.ID, primary.ID, voided.ID, voided.Revision)
	must(t, err)
	logAs(contributor, first, firstChild, "", workDate, 9, "open-task-time")
	logTime(first, noGrant, "", workDate, 800, "no-task-grant")
	logTime(first, internal, "", workDate, 900, "restricted-task")
	logAs(contributor, second, secondChild, "", workDate, 16, "task-on-restricted-source")
	selection := []viewsmodel.PanoramaViewRecordRef{{ProjectID: first.ID, RecordID: primary.ID}, {ProjectID: first.ID, RecordID: additional.ID},
		{ProjectID: second.ID, RecordID: private.ID}}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "跨项目实际工时", SpaceID: home.ID, Visibility: "shared", Scope: "fixed", Records: &selection,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "delivery"}, {ProjectID: second.ID, TypeID: "delivery"}},
	})
	must(t, err)
	actualMeasures := []viewsmodel.PanoramaMetricMeasure{
		{ID: "actual", Operation: "sum", ColumnID: "actualMinutes"},
		{ID: "with-access", Operation: "count", Filter: &viewsmodel.RecordQueryFilter{FieldID: "actualMinutes", Operator: "is_set"}},
	}
	nodeQuery := viewsmodel.PanoramaMetricQueryInput{Object: "node",
		DateRange:       &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-07"},
		ActualDateRange: &viewsmodel.PanoramaMetricDateRange{StartDate: workDate, EndDate: workDate},
		Filter:          &viewsmodel.RecordQueryFilter{FieldID: "name", Operator: "eq", Value: json.RawMessage(`"受理"`)},
		Dimensions:      []viewsmodel.PanoramaMetricDimension{{Kind: "project"}},
		Measures: append(append([]viewsmodel.PanoramaMetricMeasure{}, actualMeasures...),
			viewsmodel.PanoramaMetricMeasure{ID: "planned", Operation: "sum", ColumnID: "allocatedMinutes"},
			viewsmodel.PanoramaMetricMeasure{ID: "difference", Operation: "formula", Formula: &viewsmodel.PanoramaMetricFormula{
				Operator: "subtract", Left: viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "actual"}, Right: viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "planned"},
			}}),
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "计划投入与实际工时", Query: nodeQuery})
	must(t, err)
	query := func(input viewsmodel.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, input)
		must(t, err)
		return result
	}
	bucket := func(result metricsfixture.PanoramaMetricResult, key string) metricsfixture.PanoramaMetricBucket {
		t.Helper()
		for _, found := range result.Buckets {
			if len(found.Keys) == 1 && found.Keys[0] != nil && *found.Keys[0] == key {
				return found
			}
		}
		t.Fatalf("missing project bucket %s: %+v", key, result)
		return metricsfixture.PanoramaMetricBucket{}
	}
	check := func(bucket metricsfixture.PanoramaMetricBucket, expected map[string]string) {
		t.Helper()
		for id, want := range expected {
			value := bucket.Values[id]
			if (value == nil) != (want == "") || value != nil && *value != want {
				t.Fatalf("unexpected metric %s for %+v: wanted %q", id, bucket, want)
			}
		}
	}
	result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	check(bucket(result, first.ID), map[string]string{"actual": "70", "planned": "36", "difference": "34", "with-access": "2"})
	check(bucket(result, second.ID), map[string]string{"actual": "", "planned": "16", "difference": "", "with-access": "0"})
	drill := metricsfixture.PanoramaMetricDrilldownInput{Keys: []*string{&first.ID}, MeasureID: "actual", Limit: 1,
		ViewRevision: result.ViewRevision, ChartRevision: chart.Revision}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, drill)
	must(t, err)
	if page.NextCursor == "" || len(page.Items) != 1 {
		t.Fatalf("expected paginated actual-time drilldown: %+v", page)
	}
	drill.Cursor = page.NextCursor
	next, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, drill)
	must(t, err)
	wanted := map[string]int64{primary.ID: 50, additional.ID: 20}
	for _, item := range append(page.Items, next.Items...) {
		if item.Object == nil || item.Object.ActualMinutes == nil || *item.Object.ActualMinutes != wanted[item.Record.ID] {
			t.Fatalf("invalid actual-time object projection: %+v", item)
		}
		raw, err := json.Marshal(item)
		must(t, err)
		if strings.Contains(string(raw), privateNote) || strings.Contains(string(raw), primaryEntry.ID) {
			t.Fatalf("private ledger data entered drilldown: %s", raw)
		}
		delete(wanted, item.Record.ID)
	}
	if len(wanted) != 0 || next.NextCursor != "" {
		t.Fatalf("drilldown did not reconcile authorized records: %+v", wanted)
	}
	plannedOnly := nodeQuery
	plannedOnly.ActualDateRange = nil
	plannedOnly.Measures = []viewsmodel.PanoramaMetricMeasure{{ID: "planned", Operation: "sum", ColumnID: "allocatedMinutes"}}
	plannedPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(plannedOnly), Keys: []*string{&first.ID}, ViewRevision: query(plannedOnly).ViewRevision, MeasureID: "planned",
	})
	must(t, err)
	if len(plannedPage.Items) != 2 || plannedPage.Items[0].Object.ActualMinutes != nil || plannedPage.Items[1].Object.ActualMinutes != nil {
		t.Fatalf("planned-only drilldown disclosed actual-time metadata: %+v", plannedPage)
	}
	allNodes := nodeQuery
	allNodes.Filter = nil
	allNodes.Measures = actualMeasures
	check(bucket(query(allNodes), first.ID), map[string]string{"actual": "70"})
	allDates := nodeQuery
	allDates.ActualDateRange = nil
	check(bucket(query(allDates), first.ID), map[string]string{"actual": "100"})
	subtasks := viewsmodel.PanoramaMetricQueryInput{Object: "subtask", ActualDateRange: nodeQuery.ActualDateRange,
		Dimensions: nodeQuery.Dimensions, Measures: actualMeasures}
	check(bucket(query(subtasks), first.ID), map[string]string{"actual": "9", "with-access": "1"})
	check(bucket(query(subtasks), second.ID), map[string]string{"actual": "16", "with-access": "1"})
	filterOnly := subtasks
	filterOnly.Filter = &viewsmodel.RecordQueryFilter{FieldID: "actualMinutes", Operator: "gt", Value: json.RawMessage("10")}
	filterOnly.Measures = []viewsmodel.PanoramaMetricMeasure{{ID: "rows", Operation: "count"}}
	filtered := query(filterOnly)
	if len(filtered.Buckets) != 1 {
		t.Fatalf("actual minutes filter selected unreadable or out-of-range rows: %+v", filtered)
	}
	check(bucket(filtered, second.ID), map[string]string{"rows": "1"})
	missingReference := subtasks
	missingReference.Measures = []viewsmodel.PanoramaMetricMeasure{{ID: "rows", Operation: "count"}}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, missingReference)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_metric_actual_date_range")

	byMember := viewsmodel.PanoramaMetricQueryInput{Object: "node_contributor", ActualDateRange: nodeQuery.ActualDateRange,
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "actual", Operation: "sum", ColumnID: "actualMinutes"},
			{ID: "entries", Operation: "sum", ColumnID: "entryCount"}, {ID: "pairs", Operation: "count"}},
	}
	memberResults := query(byMember)
	if len(memberResults.Buckets) != 2 {
		t.Fatalf("contributors included an unobserved or unauthorized person: %+v", memberResults)
	}
	check(bucket(memberResults, admin.MemberID), map[string]string{"actual": "30", "entries": "2", "pairs": "2"})
	check(bucket(memberResults, contributor.MemberID), map[string]string{"actual": "40", "entries": "2", "pairs": "1"})

	memberTaskQuery := byMember
	memberTaskQuery.Object = "subtask_contributor"
	memberResults = query(memberTaskQuery)
	if len(memberResults.Buckets) != 1 {
		t.Fatalf("child contributors included a restricted or unenrolled task: %+v", memberResults)
	}
	check(bucket(memberResults, contributor.MemberID), map[string]string{"actual": "25", "entries": "2", "pairs": "2"})
	countsOnly := byMember
	countsOnly.Measures = []viewsmodel.PanoramaMetricMeasure{{ID: "pairs", Operation: "count"}}
	countsOnly.ActualDateRange = &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-09", EndDate: "2026-12-09"}
	memberResults = query(countsOnly)
	if len(memberResults.Buckets) != 1 {
		t.Fatalf("registration date did not select contributor grain for count-only metrics: %+v", memberResults)
	}
	check(bucket(memberResults, admin.MemberID), map[string]string{"pairs": "1"})
	invalidContributor := byMember
	invalidContributor.DateRange = nodeQuery.DateRange
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, invalidContributor)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_metric_date_range")
	invalidContributor.DateRange = nil
	invalidContributor.Measures = []viewsmodel.PanoramaMetricMeasure{{ID: "plans", Operation: "sum", ColumnID: "estimatedMinutes"}}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, invalidContributor)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")

	memberDrillQuery := byMember
	memberDrillQuery.Search = "工时统计 A"
	memberDrillQuery.Dimensions = nil
	memberDrill := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(memberDrillQuery), Keys: []*string{}, ViewRevision: query(memberDrillQuery).ViewRevision, MeasureID: "actual", Limit: 1}
	memberPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, memberDrill)
	must(t, err)
	if len(memberPage.Items) != 1 || memberPage.NextCursor == "" {
		t.Fatalf("the first contributor did not produce a continuation: %+v", memberPage)
	}
	memberDrill.Cursor = memberPage.NextCursor
	memberNext, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, memberDrill)
	must(t, err)
	if len(memberNext.Items) != 1 || memberNext.NextCursor != "" {
		t.Fatalf("the second contributor reused the same object key: %+v", memberNext)
	}
	wantContributors := map[string]struct{ minutes, entries int64 }{admin.MemberID: {10, 1}, contributor.MemberID: {40, 2}}
	for _, item := range append(memberPage.Items, memberNext.Items...) {
		if item.Record.ID != primary.ID || item.Object == nil || item.Object.Kind != "node_contributor" || item.Object.ID != "intake" ||
			item.Object.EntryCount == nil || item.Object.ActualMinutes == nil || item.Object.EstimatedMinutes != nil {
			t.Fatalf("invalid contributor drilldown projection: %+v", item)
		}
		want, exists := wantContributors[item.Object.MemberID]
		if !exists || want.minutes != *item.Object.ActualMinutes || want.entries != *item.Object.EntryCount {
			t.Fatalf("unexpected contributor drilldown totals: %+v", item)
		}
		delete(wantContributors, item.Object.MemberID)
	}
	if len(wantContributors) != 0 {
		t.Fatalf("missing contributor from the same node: %+v", wantContributors)
	}
	activePrimary, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), first.ID, primary.ID)
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, first.ID, primary.ID, workitemtx.UpdateRecordTxInput{Revision: activePrimary.Revision,
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}}})
	must(t, err)
	check(bucket(query(byMember), contributor.MemberID), map[string]string{"actual": "40", "entries": "2", "pairs": "1"})

	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), first.ID)
	must(t, err)
	current, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), first.ID, additional.ID)
	must(t, err)
	migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: additional.ID, ExpectedRevision: current.WorkItemRevision, TargetWorkflowID: alternateFlow}}}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), first.ID, migration)
	must(t, err)
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), first.ID, migration, preview.PreviewHash)
	must(t, err)
	check(bucket(query(nodeQuery), first.ID), map[string]string{"actual": "50", "with-access": "2"})
	logTime(first, additional, "intake", workDate, 5, "new-pin-entry")
	check(bucket(query(nodeQuery), first.ID), map[string]string{"actual": "55"})
	drill.Cursor = ""
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, drill)
	must(t, err)
	if page.NextCursor == "" {
		t.Fatalf("expected a continuation before grant revocation: %+v", page)
	}
	drill.Cursor = page.NextCursor
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	check(bucket(query(nodeQuery), first.ID), map[string]string{"actual": "", "with-access": "0"})
	if memberResults := query(byMember); len(memberResults.Buckets) != 0 {
		t.Fatalf("group revocation left contributor identities in the chart: %+v", memberResults)
	}
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	boundarySelection := []viewsmodel.PanoramaViewRecordRef{{ProjectID: first.ID, RecordID: excluded.ID}}
	boundaryView, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "贡献人规模边界", SpaceID: home.ID, Visibility: "shared", Scope: "fixed", Records: &boundarySelection,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "delivery"}},
	})
	must(t, err)
	_, err = db.ExecContext(ctx, `WITH fixture AS MATERIALIZED (
			SELECT 'contributor-boundary-' || n AS member_id, ('019b76da-a802-7a87-858d-' || lpad(n::text,12,'0'))::uuid AS user_id
			FROM generate_series(1,5000) n
		), accounts AS (
			INSERT INTO users (id,name) SELECT user_id,'样例登记人' FROM fixture RETURNING id
		)
		INSERT INTO tenant_members (tenant_id,id,user_id)
		SELECT $1,fixture.member_id,accounts.id FROM fixture JOIN accounts ON accounts.id=fixture.user_id`, admin.TenantID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO work_time_entries (tenant_id,project_id,record_id,id,member_id,
			node_id,workflow_type_id,workflow_id,workflow_config_revision,work_date,minutes)
		SELECT r.tenant_id,r.project_id,r.id,gen_random_uuid(),member.id,'intake',r.type_id,r.flow_key,r.flow_config_revision,
			CASE WHEN member.id='contributor-boundary-5000' THEN DATE '2026-12-09' ELSE DATE '2026-12-08' END,1
		FROM records r JOIN tenant_members member ON member.tenant_id=r.tenant_id AND member.id LIKE 'contributor-boundary-%'
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, admin.TenantID, first.ID, excluded.ID)
	must(t, err)
	boundary := viewsmodel.PanoramaMetricQueryInput{Object: "node_contributor", ActualDateRange: nodeQuery.ActualDateRange,
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "pairs", Operation: "count"}}}
	bounded, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, admin), boundaryView.ID, boundary)
	must(t, err)
	if len(bounded.Buckets) != 1 || bounded.Buckets[0].RowCount != 5000 {
		t.Fatalf("report rejected permitted contributor rows at the limit: %+v", bounded)
	}
	boundary.ActualDateRange = nil
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, admin), boundaryView.ID, boundary)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_contributor_limit")
}
