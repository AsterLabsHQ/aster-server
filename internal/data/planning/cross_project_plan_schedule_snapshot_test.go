package planning

import (
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestCrossProjectPlanScheduleAuthorizesSparseChangeByActivity(t *testing.T) {
	first := CrossProjectPlanReference{ProjectID: "first", RecordID: "one"}
	second := CrossProjectPlanReference{ProjectID: "second", RecordID: "two"}
	origin := CrossProjectPlanEndpoint{ProjectID: "first", RootRecordID: "one", ActivityID: "record:one"}
	target := CrossProjectPlanEndpoint{ProjectID: "second", RootRecordID: "two", ActivityID: "record:two"}
	snapshot := crossProjectPlanScheduleSnapshot{
		calendar: defaultTenantWorkCalendar(),
		parts: []crossProjectPlanSchedulePart{
			{ref: first, snapshot: recordPlanScheduleSnapshot{rows: []planningbiz.RecordPlanRow{
				{ID: "record:unrelated", RecordID: "unrelated", Kind: "task"},
				{ID: origin.ActivityID, RecordID: "one", Kind: "task", CanEditTaskDependencies: true},
			}}},
			{ref: second, snapshot: recordPlanScheduleSnapshot{rows: []planningbiz.RecordPlanRow{
				{ID: target.ActivityID, RecordID: "two", Kind: "task", CanEditTaskDependencies: true},
			}}},
		},
		positions: map[string]int{"first/record:unrelated": 0, "first/record:one": 0, "second/record:two": 1},
		links:     []crossProjectPlanScheduleLink{{Predecessor: origin, Target: target, Kind: taskDependencyFinishToStart}},
	}
	input := planningbiz.CrossProjectPlanScheduleInput{Direction: "forward", Change: &CrossProjectPlanScheduleChange{
		CrossProjectPlanEndpoint: origin, Date: "2026-12-08",
	}}
	if err := snapshot.plan(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if items := snapshot.parts[0].items; len(items) != 1 || items[0].RowID != origin.ActivityID {
		t.Fatalf("preview included an unrelated activity: %+v", items)
	}
	items := snapshot.previewItems(snapshot.parts[1].items)
	if len(items) != 1 || items[0].RowID != target.ActivityID || items[0].Schedule.StartDate != "2026-12-09" ||
		len(items[0].RelatedRowIDs) != 0 || len(items[0].RelatedActivities) != 1 || items[0].RelatedActivities[0] != origin {
		t.Fatalf("unexpected target activity and dependency cause: %+v", items)
	}
	snapshot.parts[0].snapshot.rows[0].CanEditTaskDependencies = true
	snapshot.parts[1].snapshot.rows[0].CanEditTaskDependencies = false
	requirePlanScheduleError(t, snapshot.plan(t.Context(), input), "record_action_forbidden")
}

func TestCrossProjectPlanScheduleIncludesNativeDependenciesBetweenRoots(t *testing.T) {
	const upstream = "record:upstream"
	const relay = "record:relay"
	const target = "record:target"
	native := recordPlanScheduleEdge{From: upstream, To: relay, Kind: taskDependencyFinishToStart}
	snapshot := crossProjectPlanScheduleSnapshot{
		calendar: defaultTenantWorkCalendar(),
		parts: []crossProjectPlanSchedulePart{
			{
				ref: CrossProjectPlanReference{ProjectID: "first", RecordID: "relay"},
				snapshot: recordPlanScheduleSnapshot{
					rows:  []planningbiz.RecordPlanRow{{ID: relay, RecordID: "relay", Kind: "task", CanEditTaskDependencies: true}},
					edges: []recordPlanScheduleEdge{native},
				},
			},
			{
				ref: CrossProjectPlanReference{ProjectID: "first", RecordID: "upstream"},
				snapshot: recordPlanScheduleSnapshot{
					rows:  []planningbiz.RecordPlanRow{{ID: upstream, RecordID: "upstream", Kind: "task", CanEditTaskDependencies: true}},
					edges: []recordPlanScheduleEdge{native},
				},
			},
			{
				ref: CrossProjectPlanReference{ProjectID: "second", RecordID: "target"},
				snapshot: recordPlanScheduleSnapshot{
					rows: []planningbiz.RecordPlanRow{{ID: target, RecordID: "target", Kind: "task", CanEditTaskDependencies: true}},
				},
			},
		},
		positions: map[string]int{"first/" + relay: 0, "first/" + upstream: 1, "second/" + target: 2},
		links: []crossProjectPlanScheduleLink{{
			Predecessor: CrossProjectPlanEndpoint{ProjectID: "first", RootRecordID: "relay", ActivityID: relay},
			Target:      CrossProjectPlanEndpoint{ProjectID: "second", RootRecordID: "target", ActivityID: target},
			Kind:        taskDependencyFinishToStart,
		}},
	}
	input := planningbiz.CrossProjectPlanScheduleInput{AnchorDate: "2026-12-04", Direction: "forward"}
	if err := snapshot.plan(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	for index, want := range []string{"2026-12-07", "2026-12-04", "2026-12-08"} {
		items := snapshot.parts[index].items
		if len(items) != 1 || items[0].Schedule.StartDate != want {
			t.Fatalf("part %d: want start date %s, got %+v", index, want, items)
		}
	}
	local := snapshot.parts[0].snapshot
	requirePlanScheduleError(t, requireRecordPlanScheduleEdgeScope(local.rows, local.edges), "record_plan_schedule_incomplete_scope")
	delete(snapshot.positions, "first/"+upstream)
	requirePlanScheduleError(t, snapshot.requireLinkedScope(t.Context()), "record_plan_schedule_incomplete_scope")
}

func TestCrossProjectPlanScheduleUsesQualifiedRows(t *testing.T) {
	const task = "record:root"
	const node = "node:root:gate"
	upstream := CrossProjectPlanEndpoint{ProjectID: "upstream", RootRecordID: "root", ActivityID: task}
	downstream := CrossProjectPlanEndpoint{ProjectID: "downstream", RootRecordID: "root", ActivityID: task}
	rule := testRecordPlanDateRule(task, "finish", node, "start", 0)
	snapshot := crossProjectPlanScheduleSnapshot{
		calendar: defaultTenantWorkCalendar(),
		parts: []crossProjectPlanSchedulePart{
			{
				ref: CrossProjectPlanReference{ProjectID: "upstream", RecordID: "root"},
				snapshot: recordPlanScheduleSnapshot{rows: []planningbiz.RecordPlanRow{
					{ID: task, RecordID: "root", Kind: "task", CanEditTaskDependencies: true},
				}},
			},
			{
				ref: CrossProjectPlanReference{ProjectID: "downstream", RecordID: "root"},
				snapshot: recordPlanScheduleSnapshot{
					rows: []planningbiz.RecordPlanRow{
						{ID: task, RecordID: "root", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
						{ID: node, RecordID: "root", NodeID: "gate", Kind: "node"},
					},
					edges: []recordPlanScheduleEdge{rule},
				},
			},
		},
		positions: map[string]int{"upstream/" + task: 0, "downstream/" + task: 1, "downstream/" + node: 1},
		links:     []crossProjectPlanScheduleLink{{Predecessor: upstream, Target: downstream, Kind: taskDependencyFinishToStart}},
	}
	input := planningbiz.CrossProjectPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward",
		Durations: []CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: upstream, Workdays: 2}},
		Fixed:     []CrossProjectPlanEndpoint{downstream},
	}
	if err := snapshot.plan(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	last := snapshot.parts[1].items
	if len(snapshot.parts[0].items) != 1 || len(last) != 2 ||
		snapshot.parts[0].items[0].RowID != task || snapshot.parts[0].items[0].Schedule.DueDate != "2026-12-07" ||
		last[0].RowID != task || !last[0].Fixed || last[0].Changed || last[1].RowID != node || last[1].Schedule.StartDate != "2026-12-10" {
		t.Fatalf("unexpected partitioned calculation: upstream=%+v downstream=%+v", snapshot.parts[0].items, last)
	}
	if rule.Rule.SourceRowID != task || rule.Rule.TargetRowID != node {
		t.Fatalf("local rule was mutated: %+v", rule.Rule)
	}
	if err := snapshot.plan(t.Context(), input); err != nil || len(snapshot.parts[1].items) != 2 {
		t.Fatalf("repeated calculation must replace the preview items: %+v, %v", snapshot.parts[1].items, err)
	}
	input.Fixed[0].RootRecordID = "wrong"
	requirePlanScheduleError(t, snapshot.plan(t.Context(), input), "invalid_record_plan_schedule")
}

func TestCrossProjectPlanScheduleUsesIndependentDateRules(t *testing.T) {
	const rowID = "record:root"
	source := CrossProjectPlanEndpoint{ProjectID: "source", RootRecordID: "root", ActivityID: rowID}
	target := CrossProjectPlanEndpoint{ProjectID: "target", RootRecordID: "root", ActivityID: rowID}
	row := planningbiz.RecordPlanRow{ID: rowID, RecordID: "root", Kind: "task", CanEditTaskDependencies: true}
	snapshot := crossProjectPlanScheduleSnapshot{
		calendar: defaultTenantWorkCalendar(),
		parts: []crossProjectPlanSchedulePart{
			{ref: CrossProjectPlanReference{ProjectID: "source", RecordID: "root"}, snapshot: recordPlanScheduleSnapshot{rows: []planningbiz.RecordPlanRow{row}}},
			{ref: CrossProjectPlanReference{ProjectID: "target", RecordID: "root"}, snapshot: recordPlanScheduleSnapshot{rows: []planningbiz.RecordPlanRow{row}}},
		},
		positions: map[string]int{"source/" + rowID: 0, "target/" + rowID: 1},
		dateRules: []CrossProjectPlanDateRule{
			{Source: source, SourceDate: "finish", Target: target, TargetDate: "start", OffsetWorkdays: 1},
			{Source: source, SourceDate: "start", Target: target, TargetDate: "finish", OffsetWorkdays: 5},
		},
	}
	input := planningbiz.CrossProjectPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward",
		Durations: []CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: source, Workdays: 2}},
	}
	rules := snapshot.dateRules
	snapshot.dateRules = rules[:1]
	if err := snapshot.plan(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if items := snapshot.parts[1].items; len(items) != 1 || items[0].Schedule.StartDate != "2026-12-09" {
		t.Fatalf("finish-to-start rule must cross the weekend and add one workday: %+v", items)
	}
	snapshot.dateRules = rules
	if err := snapshot.plan(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if items := snapshot.parts[1].items; len(items) != 1 || items[0].Schedule.StartDate != "2026-12-10" {
		t.Fatalf("date rules on both boundaries must constrain the target: %+v", items)
	}
	if err := snapshot.requireAcyclic(); err != nil {
		t.Fatal(err)
	}
	snapshot.links = []crossProjectPlanScheduleLink{{Predecessor: target, Target: source, Kind: taskDependencyFinishToStart}}
	requirePlanScheduleError(t, snapshot.requireAcyclic(), "record_plan_schedule_cycle")
	snapshot.links = nil
	snapshot.dateRules[0].Source.RootRecordID = "outside"
	requirePlanScheduleError(t, snapshot.requireLinkedScope(t.Context()), "record_plan_schedule_incomplete_scope")
}

func TestCrossProjectPlanScheduleDateRuleFingerprintCompatibility(t *testing.T) {
	snapshot := crossProjectPlanScheduleSnapshot{dateRules: []CrossProjectPlanDateRule{}}
	legacy, err := snapshot.undoFence()
	if err != nil || legacy != "5b293494c085e25434bbd434a30845cf6fca8e8512a368b9e687e66f30cbfb04" {
		t.Fatalf("fingerprint changed before cross-project date rules exist: %s, %v", legacy, err)
	}
	snapshot.dateRules = []CrossProjectPlanDateRule{{ID: "rule", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: -1}}
	first, err := snapshot.undoFence()
	if err != nil || first == legacy {
		t.Fatalf("fingerprint did not include a date rule: %s, %v", first, err)
	}
	snapshot.dateRules[0].OffsetWorkdays = 0
	changed, err := snapshot.undoFence()
	if err != nil || changed == first {
		t.Fatalf("fingerprint did not include the updated offset: %s, %v", changed, err)
	}
}
