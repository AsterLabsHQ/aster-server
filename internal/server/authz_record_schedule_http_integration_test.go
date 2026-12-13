package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const ganttOverallField = "schedule-window"

type scheduleHTTPPage struct {
	treeHTTPPage
	Bars          []schedulequery.Bar          `json:"bars"`
	PeerBars      []schedulequery.Bar          `json:"peerBars"`
	Dependencies  []schedulequery.Dependency   `json:"dependencies"`
	CriticalPaths []schedulequery.CriticalPath `json:"criticalPaths"`
}

func TestProjectViewScheduleDragCommandsHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	queryPath := saveScheduleHTTPView(t, world, true, false)
	projectPath := "/open/v1/projects/" + world.project.ID
	parent := world.ticket("Portfolio item", "", "1", false)
	child := world.ticket("Actual plan root", "", "1", false)
	world.http.request(http.MethodPost, projectPath+"/links", world.owner,
		workitemmodel.Link{RelationID: "schedule-hierarchy", SourceID: parent.ID, TargetID: child.ID}, http.StatusCreated)
	childPath := projectPath + "/records/" + child.ID
	current := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, childPath, world.owner, nil, http.StatusOK)
	setScheduleHTTPOverall(t, world, childPath, current.Revision, "2026-06-01", "2026-06-05")
	estimate := 60
	setGanttNodeSchedule(t, world, world.project.ID, child.ID, planningmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02", EstimateMinutes: &estimate})
	task := createGanttTask(t, world, world.project.ID, child.ID, "public-plan-task", "Implementation", "2026-06-03", "2026-06-04")
	window := schedulequery.Query{StartDate: "2026-06-01", EndDate: "2026-06-20", TreeQuery: viewsquery.TreeQuery{ExpandDepth: 2}}
	read := func(t *testing.T) scheduleHTTPPage {
		t.Helper()
		transport := world.http
		transport.t = t
		return configurationHTTPDecode[scheduleHTTPPage](transport, http.MethodPost, queryPath, world.owner, window, http.StatusOK)
	}
	page := read(t)
	if len(page.Rows) != 2 || page.Rows[0].Record.ID != parent.ID || page.Rows[1].Record.ID != child.ID ||
		page.Rows[1].ParentID != parent.ID || page.Rows[1].Level != 2 || !page.Rows[1].Record.Revision.Valid() {
		t.Fatalf("Gantt tree lost its second-level row or opaque revision: %+v", page.Rows)
	}
	overall := requireGanttBar(t, page.Bars, "work_item", child.ID)
	if !overall.WorkItemRevision.Valid() || overall.DateRangeFieldID != ganttOverallField || overall.EndDate != "2026-06-05" {
		t.Fatalf("overall bar lacks the PATCH field, dates, or opaque revision: %+v", overall)
	}
	setScheduleHTTPOverall(t, world, childPath, workitemmodel.WorkItemRevision(overall.WorkItemRevision), "2026-06-02", "2026-06-08")
	if bar := requireGanttBar(t, read(t).Bars, "work_item", child.ID); bar.StartDate != "2026-06-02" || bar.EndDate != "2026-06-08" {
		t.Fatalf("the existing work item PATCH did not change the overall bar: %+v", bar)
	}

	for _, fixture := range []struct {
		kind, recordID, id, start, end string
	}{
		{"node", child.ID, "node:" + child.ID + ":intake", "2026-06-08", "2026-06-09"},
		{"task", task.ID, "record:" + task.ID, "2026-06-10", "2026-06-11"},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			transport := world.http
			transport.t = t
			bar := requireGanttBar(t, read(t).Bars, fixture.kind, fixture.recordID)
			if bar.PlanRootID != child.ID || bar.ActivityID != fixture.id || bar.ProjectID != world.project.ID {
				t.Fatalf("activity points at displayed parent instead of its actual plan root: %+v", bar)
			}
			if fixture.kind == "node" && (!bar.ScheduleRequired || bar.NodeID != "intake") {
				t.Fatalf("pinned workflow node metadata missing: %+v", bar)
			}
			planPath := "/open/v1/projects/" + bar.ProjectID + "/records/" + bar.PlanRootID + "/plan"
			scope := configurationHTTPDecode[planningbiz.RecordPlanScheduleScope](transport, http.MethodGet, planPath+"/schedule-scope", world.owner, nil, http.StatusOK)
			if len(scope.Plans) != 1 || scope.Plans[0].RecordID != child.ID {
				t.Fatalf("unexpected direct edit scope: %+v", scope)
			}
			plan := scope.Plans[0]
			activityIndex := slices.IndexFunc(plan.Activities, func(activity planningdata.RecordPlanScheduleScopeActivity) bool {
				return activity.RowID == bar.ActivityID
			})
			if activityIndex < 0 {
				t.Fatalf("activity %s is absent from its real plan scope: %+v", bar.ActivityID, plan.Activities)
			}
			change := &planningdata.RecordPlanScheduleChange{
				RowID: bar.ActivityID, ExpectedRecordRevision: &plan.Activities[activityIndex].RecordRevision,
				Schedule: &planningbiz.Schedule{StartDate: fixture.start, DueDate: fixture.end, EstimateMinutes: bar.EstimateMinutes},
			}
			if fixture.kind == "node" {
				change.ExpectedPlanRevision = &plan.PlanRevision
			}
			input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: change}
			preview := configurationHTTPDecode[planningbiz.RecordPlanSchedulePreview](transport, http.MethodPost, planPath+"/schedule:preview", world.owner, input, http.StatusOK)
			if preview.PreviewHash == "" || !slices.ContainsFunc(preview.Items, func(item planningdata.RecordPlanScheduleItem) bool {
				return item.RowID == fixture.id && item.Changed && item.Schedule.StartDate == fixture.start && item.Schedule.DueDate == fixture.end
			}) {
				t.Fatalf("preview did not resolve exact dates for the dragged activity: %+v", preview)
			}
			check := func(start, end string) {
				t.Helper()
				current := requireGanttBar(t, read(t).Bars, fixture.kind, fixture.recordID)
				if current.StartDate != start || current.EndDate != end {
					t.Fatalf("activity dates %+v, want %s–%s", current, start, end)
				}
			}
			check(bar.StartDate, bar.EndDate)
			apply := planningbiz.ApplyRecordPlanScheduleInput{RecordPlanScheduleInput: input, PreviewHash: preview.PreviewHash}
			result := configurationHTTPDecode[planningbiz.RecordPlanScheduleApplyResult](transport, http.MethodPost, planPath+"/schedule:apply", world.owner, apply, http.StatusOK)
			if result.ChangedCount == 0 || result.ApplicationID == "" {
				t.Fatalf("schedule apply lacks a reversible change: %+v", result)
			}
			check(fixture.start, fixture.end)
			transport.request(http.MethodPost, planPath+"/schedule:undo", world.owner, map[string]string{"applicationId": result.ApplicationID}, http.StatusOK)
			check(bar.StartDate, bar.EndDate)
		})
	}
}

func TestAuthorizationGanttHiddenDatesDependenciesAndPeersHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	queryPath := saveScheduleHTTPView(t, world, false, true)
	root := world.ticket("Local plan", "", "1", false)
	rootPath := "/open/v1/projects/" + world.project.ID + "/records/" + root.ID
	current := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, rootPath, world.owner, nil, http.StatusOK)
	setScheduleHTTPOverall(t, world, rootPath, current.Revision, "2026-06-01", "2026-06-04")
	local := createGanttTask(t, world, world.project.ID, root.ID, "public-plan-task", "Local task", "2026-06-01", "2026-06-04")
	window := schedulequery.Query{StartDate: "2026-06-01", EndDate: "2026-06-20"}
	query := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(string) (string, any) { return queryPath, window })
	}
	appAuth, _ := installTreeReaderApplication(world)
	readers := []testworld.Query{query(world.readOnly), query(appAuth)}
	baseline := make([][]testworld.Response, len(readers))
	for i, reader := range readers {
		baseline[i] = captureAuthzWorld(t, "readable schedule baseline", reader, http.StatusOK, 1)
		if bytes.Contains(baseline[i][0].Body, []byte(ganttOverallField)) {
			t.Fatalf("readable baseline exposes the restricted date field: %s", baseline[i][0].Body)
		}
		var page scheduleHTTPPage
		if err := json.Unmarshal(baseline[i][0].Body, &page); err != nil {
			t.Fatal(err)
		}
		if bar := requireGanttBar(t, page.Bars, "task", local.ID); bar.PlanRootID != root.ID || bar.EndDate != "2026-06-04" {
			t.Fatalf("authorized reader %d did not receive the local plan schedule: %+v", i, bar)
		}
	}
	assertUnchanged := func(label string, secrets ...string) {
		t.Helper()
		for i, reader := range readers {
			pages := captureAuthzWorld(t, label, reader, http.StatusOK, 1)
			if err := testworld.Equal(baseline[i], pages); err != nil {
				t.Errorf("observer %d changed after %s: %v", i, label, err)
			}
			for _, secret := range secrets {
				if bytes.Contains(pages[0].Body, []byte(secret)) {
					t.Errorf("observer %d saw secret %q after %s: %s", i, secret, label, pages[0].Body)
				}
			}
		}
	}
	ownerPage := func() scheduleHTTPPage {
		return configurationHTTPDecode[scheduleHTTPPage](world.http, http.MethodPost, queryPath, world.owner, window, http.StatusOK)
	}
	setScheduleHTTPOverall(t, world, rootPath, workitemmodel.WorkItemRevision(requireGanttBar(t, ownerPage().Bars, "work_item", root.ID).WorkItemRevision), "2026-06-08", "2026-06-09")
	assertUnchanged("real hidden date field PATCH", ganttOverallField, "2026-06-08")
	if bar := requireGanttBar(t, ownerPage().Bars, "work_item", root.ID); bar.StartDate != "2026-06-08" {
		t.Fatalf("owner did not see the hidden date positive control: %+v", bar)
	}
	hidden := createGanttTask(t, world, world.project.ID, root.ID, "private-plan-task", "Hidden successor", "2026-06-05", "2026-06-09")
	assertUnchanged("hidden task creation", hidden.ID)
	proof := authzWorldResult(world.planning.RecordPlanActivityRevision(world.ctx, planningActorForAPITest(t, world.admin), world.project.ID, root.ID, "record:"+hidden.ID)).require(t)
	authzWorldResult(world.planning.UpdateRecordPlanTaskDependencies(world.ctx, planningActorForAPITest(t, world.admin), world.project.ID, root.ID, hidden.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: proof.Revision, Set: []planningbiz.TaskDependency{{PredecessorID: local.ID, Kind: "finish_to_start"}}})).require(t)
	assertUnchanged("hidden task dependency", hidden.ID)
	if !slices.ContainsFunc(ownerPage().Dependencies, func(edge schedulequery.Dependency) bool {
		return edge.Predecessor.ActivityID == "record:"+local.ID && edge.Target.ActivityID == "record:"+hidden.ID
	}) {
		t.Fatal("owner did not see the hidden dependency positive control")
	}
	assertExternalGanttPeer(t, world, queryPath, window, root, local, query(world.reader))
}

func assertExternalGanttPeer(t *testing.T, world authzWorkItemWorld, queryPath string, window schedulequery.Query, root, local workitemmodel.Record, localReader testworld.Query) {
	t.Helper()
	definitions := newDefinitionTestService(world.db, world.identity)
	authzWorldResult(definitions.SetProjectMember(world.ctx, definitionActorForAPITest(t, world.admin), world.project.ID, world.editor.MemberID, "admin")).require(t)
	definition := workItemDeliveryDefinition("donor", "External delivery", "")
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "public-plan-task", Key: "public-plan-task", Name: "External task", IsTask: true})
	configureGanttWorkflow(&definition.Workflows[0], "External intake")
	donor := authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor, configmodel.CreateProjectInput{Name: "External schedule", SpaceID: world.project.SpaceID}, definition)).require(t)
	donorRoot := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, donor.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "ticket-donor", Title: "External plan", Values: map[string]json.RawMessage{"state-donor": json.RawMessage(`"done-donor"`)},
	}, "")).require(t)
	setGanttNodeSchedule(t, world, donor.ID, donorRoot.ID, planningmodel.Schedule{StartDate: "2026-06-08", DueDate: "2026-06-09"})
	donorTask := createGanttTask(t, world, donor.ID, donorRoot.ID, "public-plan-task", "External successor", "2026-06-05", "2026-06-08")
	before := captureAuthzWorld(t, "local administrator without a peer edge", localReader, http.StatusOK, 1)
	var localPage scheduleHTTPPage
	if err := json.Unmarshal(before[0].Body, &localPage); err != nil {
		t.Fatal(err)
	}
	if len(localPage.CriticalPaths) != 1 || localPage.CriticalPaths[0].Partial || len(localPage.PeerBars) != 0 {
		t.Fatalf("expected one complete local path without peer bars: %+v", localPage)
	}
	proof := authzWorldResult(world.planning.RecordPlanActivityRevision(world.ctx, planningActorForAPITest(t, world.admin), donor.ID, donorRoot.ID, "record:"+donorTask.ID)).require(t)
	linked := true
	authzWorldResult(world.planning.UpdateCrossProjectPlanDependency(world.ctx, planningActorForAPITest(t, world.admin), donor.ID, donorRoot.ID,
		planningbiz.UpdateCrossProjectPlanDependencyInput{Revision: proof.Revision, TargetID: "record:" + donorTask.ID,
			Predecessor: planningdata.CrossProjectPlanEndpoint{ProjectID: world.project.ID, RootRecordID: root.ID, ActivityID: "record:" + local.ID},
			Kind:        "finish_to_start", ScheduleLinked: &linked,
		})).require(t)
	if err := testworld.Equal(before, captureAuthzWorld(t, "same local administrator with hidden peer", localReader, http.StatusOK, 1)); err != nil {
		t.Fatal(err)
	}
	read := func(auth string) scheduleHTTPPage {
		return configurationHTTPDecode[scheduleHTTPPage](world.http, http.MethodPost, queryPath, auth, window, http.StatusOK)
	}
	checkPeer := func(page scheduleHTTPPage, partial bool) {
		t.Helper()
		peer := requireGanttBar(t, page.PeerBars, "task", donorTask.ID)
		pred := schedulequery.Endpoint{ProjectID: world.project.ID, PlanRootID: root.ID, ActivityID: "record:" + local.ID}
		target := schedulequery.Endpoint{ProjectID: donor.ID, PlanRootID: donorRoot.ID, ActivityID: peer.ActivityID}
		if len(page.Rows) != 1 || page.Rows[0].Record.ID != root.ID || peer.ProjectID != donor.ID || peer.PlanRootID != donorRoot.ID ||
			len(page.CriticalPaths) != 1 || page.CriticalPaths[0].Partial != partial || !slices.ContainsFunc(page.Dependencies, func(edge schedulequery.Dependency) bool {
			return edge.Predecessor == pred && edge.Target == target && edge.Kind == "finish_to_start" && edge.Source == "dependency"
		}) {
			t.Fatalf("authorized peer bar, edge or path visibility missing: %+v", page)
		}
	}
	checkPeer(read(world.owner), false)
	authzWorldResult(definitions.SetProjectMember(world.ctx, definitionActorForAPITest(t, world.admin), donor.ID, world.editor.MemberID, "viewer")).require(t)
	checkPeer(read(world.reader), true)
	assertFilteredGanttPeerNode(t, world, window, root, local, donor, donorRoot, read)
}

func assertFilteredGanttPeerNode(t *testing.T, world authzWorkItemWorld, window schedulequery.Query, root, local workitemmodel.Record,
	donor definitionmodel.Project, donorRoot workitemmodel.Record, readUnfiltered func(string) scheduleHTTPPage,
) {
	t.Helper()
	donorNode := "node:" + donorRoot.ID + ":intake"
	proof := authzWorldResult(world.planning.RecordPlanActivityRevision(world.ctx, planningActorForAPITest(t, world.admin), donor.ID, donorRoot.ID, donorNode)).require(t)
	predecessor := planningmodel.CrossProjectPlanEndpoint{ProjectID: world.project.ID, RootRecordID: root.ID, ActivityID: "record:" + local.ID}
	offset := 1
	rulePath := "/open/v1/projects/" + donor.ID + "/records/" + donorRoot.ID + "/plan/cross-project-date-rules"
	world.http.request(http.MethodPatch, rulePath, world.owner, planningbiz.UpdateCrossProjectPlanDateRuleInput{
		TargetID: donorNode, Source: predecessor, Revision: proof.Revision, SourceDate: "start", TargetDate: "finish", OffsetWorkdays: &offset,
		Plans: []planningdata.CrossProjectPlanReference{{ProjectID: donor.ID, RecordID: donorRoot.ID}, {ProjectID: world.project.ID, RecordID: root.ID}},
	}, http.StatusOK)
	before := readUnfiltered(world.reader)
	peer := requireGanttBar(t, before.PeerBars, "node", donorRoot.ID)
	if peer.ActivityID != donorNode || peer.EndDate != "2026-06-09" {
		t.Fatalf("external workflow node lacks its actual schedule: %+v", peer)
	}
	hasPeerRule := func(page scheduleHTTPPage) bool {
		return slices.ContainsFunc(page.Dependencies, func(edge schedulequery.Dependency) bool {
			return edge.Source == "date_rule" && edge.Kind == "start_to_finish" && edge.Predecessor.ActivityID == predecessor.ActivityID &&
				edge.Target == (schedulequery.Endpoint{ProjectID: donor.ID, PlanRootID: donorRoot.ID, ActivityID: donorNode}) &&
				edge.OffsetWorkdays != nil && *edge.OffsetWorkdays == offset
		})
	}
	if !hasPeerRule(before) || len(before.CriticalPaths) != 1 || !before.CriticalPaths[0].Partial {
		t.Fatalf("expected authorized start-to-finish edge and limited critical path: %+v", before)
	}
	projectPath := "/open/v1/projects/" + world.project.ID
	filtered := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, viewsmodel.ViewInput{
		Name: "Gantt without external intake", Visibility: "shared", TypeID: "ticket-world", Mode: "list",
		Schedule: &viewsmodel.ProjectViewScheduleSettings{ShowTasks: true, ShowDependencies: true, NodeFilter: &viewsmodel.ProjectViewScheduleNodeFilter{Name: "Other intake"}},
	}, http.StatusCreated)
	after := configurationHTTPDecode[scheduleHTTPPage](world.http, http.MethodPost, projectPath+"/views/"+filtered.ID+"/records:query-schedule", world.reader, window, http.StatusOK)
	if slices.ContainsFunc(after.PeerBars, func(bar schedulequery.Bar) bool { return bar.ActivityID == donorNode }) ||
		slices.ContainsFunc(after.Dependencies, func(edge schedulequery.Dependency) bool {
			return edge.Target.ActivityID == donorNode || edge.Predecessor.ActivityID == donorNode
		}) ||
		len(after.PeerBars) != len(before.PeerBars)-1 || len(after.Dependencies) != len(before.Dependencies)-1 ||
		!slices.Equal(before.CriticalPaths, after.CriticalPaths) {
		t.Fatalf("node filtering changed unrelated bars/edges or critical path visibility: before %+v, after %+v", before, after)
	}
}

func saveScheduleHTTPView(t *testing.T, world authzWorkItemWorld, tree, restrictedDate bool) string {
	t.Helper()
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: ganttOverallField, Key: ganttOverallField, Name: "Overall schedule", Kind: "date_range"})
	binding := configmodel.ProjectFieldBinding{FieldID: ganttOverallField}
	if restrictedDate {
		binding.ReadRoleIDs = []string{"review-lead"}
	}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, binding)
	definition.Types[0].OverallSchedule = &configmodel.WorkItemOverallSchedule{DateRangeFieldID: ganttOverallField, EstimateFieldID: "rank-world", RoleIDs: []string{"review-lead"}}
	for i := range definition.Forms {
		definition.Forms[i].Fields = append(definition.Forms[i].Fields, configmodel.ProjectFormField{FieldID: ganttOverallField})
	}
	configureGanttWorkflow(&definition.Workflows[0], "Intake")
	input := viewsmodel.ViewInput{Name: "Gantt schedule", Visibility: "shared", TypeID: "ticket-world", Mode: "list",
		Schedule: &viewsmodel.ProjectViewScheduleSettings{ShowTasks: true, ShowDependencies: true}}
	if tree {
		definition.Relations = append(definition.Relations, configmodel.Relation{ID: "schedule-hierarchy", Name: "Child work items", ReverseName: "Parent work item",
			SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", Hierarchy: true})
		definition.HierarchyTrees = []configmodel.ProjectHierarchyTree{{ID: "gantt-tree", Name: "Delivery tree", RootTypeID: "ticket-world",
			Levels: []configmodel.ProjectHierarchyTreeLevel{{Kind: "hierarchy", RelationID: "schedule-hierarchy", TypeID: "ticket-world"}}}}
		input.Mode, input.Tree = "tree", &viewsmodel.ProjectTreeViewSettings{TreeID: "gantt-tree", Depth: 2}
	}
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)
	projectPath := "/open/v1/projects/" + world.project.ID
	view := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, input, http.StatusCreated)
	return projectPath + "/views/" + view.ID + "/records:query-schedule"
}

func configureGanttWorkflow(workflow *configmodel.ProjectWorkflow, nodeName string) {
	workflow.Transitions = nil
	workflow.Statuses = append(workflow.Statuses, configmodel.WorkflowStatus{ID: "working", Name: "In progress", Category: "in_progress"})
	workflow.NodeFlow = &configmodel.ProjectNodeFlow{StartNodeID: "intake", InProgressStatusID: "working", CompletedStatusID: "released",
		Nodes: []configmodel.ProjectWorkflowNode{{ID: "intake", Name: nodeName, Completion: "any", RoleIDs: []string{"review-lead"}, ScheduleRequired: true}},
	}
}

func setGanttNodeSchedule(t *testing.T, world authzWorkItemWorld, projectID, recordID string, schedule planningmodel.Schedule) {
	t.Helper()
	adminActor := planningActorForAPITest(t, world.admin)
	plan := authzWorldResult(world.planning.RecordPlan(world.ctx, adminActor, projectID, recordID)).require(t)
	if plan.Settings.FullRevision == nil {
		t.Fatal("complete plan revision missing for fixture setup")
	}
	authzWorldResult(world.planning.UpdateRecordPlan(world.ctx, adminActor, projectID, recordID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: plan.WorkItemRevision, SettingsRevision: *plan.Settings.FullRevision,
		RecordPlanSettings: planningbiz.RecordPlanSettings{NodeSchedules: []planningdata.RecordPlanNodeSchedule{{
			NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: schedule.StartDate, DueDate: schedule.DueDate, EstimateMinutes: schedule.EstimateMinutes},
		}}},
	})).require(t)
}

func setScheduleHTTPOverall(t *testing.T, world authzWorkItemWorld, path string, revision workitemmodel.WorkItemRevision, start, end string) {
	t.Helper()
	if !revision.Valid() {
		t.Fatal("overall date update requires the caller's opaque work item revision")
	}
	world.http.request(http.MethodPatch, path, world.owner, map[string]any{"revision": revision,
		"values": map[string]any{ganttOverallField: map[string]string{"startDate": start, "endDate": end}},
	}, http.StatusOK)
}

func createGanttTask(t *testing.T, world authzWorkItemWorld, projectID, rootID, kind, title, start, end string) workitemmodel.Record {
	t.Helper()
	return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, projectID, workitemmodel.CreateWorkItemInput{
		TypeID: kind, Title: title, OwnerID: rootID, Schedule: &workitemmodel.Schedule{StartDate: start, DueDate: end},
	}, "")).require(t)
}

func requireGanttBar(t *testing.T, bars []schedulequery.Bar, kind, recordID string) schedulequery.Bar {
	t.Helper()
	for _, bar := range bars {
		if bar.Kind == kind && bar.RecordID == recordID {
			return bar
		}
	}
	t.Fatalf("no %s bar for %s: %+v", kind, recordID, bars)
	return schedulequery.Bar{}
}
