package planning

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestDraftVisibleDeliverableEditsAreIndependent(t *testing.T) {
	const row = "node:anchor:review"
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{row: {record: workitemmodel.Record{ID: "anchor"}}},
		fields:  map[string]map[string]bool{row: {"public": true}},
		links:   map[workitemmodel.Link]bool{deliverableRelationLink(port, "anchor", "public-old"): true, deliverableRelationLink(port, "anchor", "public-new"): true},
	}
	base := &planningbiz.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"public": json.RawMessage(`"old"`), "secret": json.RawMessage(`"private"`)},
		Links:  []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"public-old", "secret-old"}}},
	}
	hiddenOnly := &planningbiz.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"public": json.RawMessage(`"old"`), "secret": json.RawMessage(`"changed"`)},
		Links:  []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"public-old", "secret-new"}}},
	}
	if got := values.projectDeliverableEdit(row, hiddenOnly, base); got != nil {
		t.Fatalf("hidden-only edit exposed a change or empty container: %+v", got)
	}
	mixed := cloneDraftDeliverables(hiddenOnly)
	mixed.Fields["public"] = json.RawMessage(`"new"`)
	mixed.Links[0].TargetIDs = []string{"public-new", "secret-new"}
	projected := values.projectDeliverableEdit(row, mixed, base)
	if projected == nil || len(projected.Fields) != 1 || string(projected.Fields["public"]) != `"new"` ||
		len(projected.Links) != 1 || !slices.Equal(projected.Links[0].TargetIDs, []string{"public-new"}) {
		t.Fatalf("visible values were lost or hidden values escaped: %+v", projected)
	}
	preserved := values.scopedTargets(row, port, []string{"public-old"}, mixed.Links[0].TargetIDs)
	if !slices.Equal(preserved, []string{"public-old", "secret-new"}) {
		t.Fatalf("scope replacement lost the hidden staged endpoint: %v", preserved)
	}
}

func TestDraftScopeSeparatesReadableEndpointsFromEditableRows(t *testing.T) {
	const (
		visible = "visible"
		hidden  = "hidden"
	)
	scope := visibleRecordPlanDraftScope{endpoints: map[string]planningbiz.RecordPlanRow{visible: {ID: visible, Kind: "task"}}}
	visibleEdge := planningbiz.PlanActivityDependency{PredecessorID: visible, Kind: planningmodel.TaskDependencyFinishToStart}
	hiddenEdge := planningbiz.PlanActivityDependency{PredecessorID: hidden, Kind: planningmodel.TaskDependencyFinishToFinish}
	projected := scope.visibleDependencyList([]planningbiz.PlanActivityDependency{hiddenEdge, visibleEdge})
	if len(projected) != 1 || projected[0] != visibleEdge || scope.rowIDs() == nil {
		t.Fatalf("dependency visibility was tied to editing or included an unreadable edge: %v", projected)
	}
	kept := scope.scopedDependencies(nil, []planningbiz.PlanActivityDependency{visibleEdge, hiddenEdge})
	if len(kept) != 1 || kept[0] != hiddenEdge {
		t.Fatalf("clearing the visible dependencies lost the hidden edge: %v", kept)
	}
}

func TestDraftScopedRevertRebasesOnlyVisibleBase(t *testing.T) {
	const rowID = "record:anchor"
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	visibleOld := planningbiz.PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningmodel.TaskDependencyFinishToStart}
	visibleLive := planningbiz.PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningmodel.TaskDependencyFinishToFinish}
	hiddenLive := planningbiz.PlanActivityDependency{PredecessorID: "hidden-live", Kind: planningmodel.TaskDependencyFinishToStart}
	hiddenDraft := planningbiz.PlanActivityDependency{PredecessorID: "hidden-staged", Kind: planningmodel.TaskDependencyFinishToStart}
	scope := visibleRecordPlanDraftScope{endpoints: map[string]planningbiz.RecordPlanRow{"visible-predecessor": {Kind: "task"}}}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{rowID: {record: workitemmodel.Record{ID: "anchor"}}},
		links:   map[workitemmodel.Link]bool{deliverableRelationLink(port, "anchor", "visible-old"): true, deliverableRelationLink(port, "anchor", "visible-live"): true},
	}
	edgesBefore := []planningbiz.PlanActivityDependency{hiddenLive, visibleOld}
	edgesLive := []planningbiz.PlanActivityDependency{hiddenLive, visibleLive}
	edgesStaged := []planningbiz.PlanActivityDependency{hiddenDraft, visibleLive}
	linkBefore := planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-live", "visible-old"}}
	linkLive := planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-live", "visible-live"}}
	linkStaged := planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-staged", "visible-live"}}
	joined := func(edges *[]planningbiz.PlanActivityDependency, link planningbiz.RecordPlanDraftDeliverableLink) planningbiz.RecordPlanDraftEdit {
		return planningbiz.RecordPlanDraftEdit{RowID: rowID, Dependencies: edges,
			Deliverables: &planningbiz.RecordPlanDraftDeliverables{Links: []planningbiz.RecordPlanDraftDeliverableLink{link}}}
	}
	prior := recordPlanDraftCell{Edit: joined(&edgesStaged, linkStaged), Base: joined(&edgesBefore, linkBefore)}
	if scope.dependencyBaseForEdit(prior, edgesLive, []planningbiz.PlanActivityDependency{visibleOld}, false) != nil ||
		len(values.linkBasesForEdit(rowID, []planningbiz.RecordPlanDraftDeliverableLink{linkLive}, []planningbiz.RecordPlanDraftDeliverableLink{linkBefore},
			[]planningbiz.RecordPlanDraftDeliverableLink{linkStaged}, []planningbiz.RecordPlanDraftDeliverableLink{linkBefore}, false)) != 0 {
		t.Fatal("a normal replacement would overwrite the base of an already-visible staged edit")
	}
	scopedRevert := prior.Edit
	scopedRevert.RebasedBase = &planningbiz.RecordPlanDraftRebasedBase{
		Dependencies: scope.dependencyBaseForEdit(prior, edgesLive, []planningbiz.PlanActivityDependency{visibleLive}, true),
		Links: values.linkBasesForEdit(rowID, []planningbiz.RecordPlanDraftDeliverableLink{linkLive}, []planningbiz.RecordPlanDraftDeliverableLink{linkBefore},
			[]planningbiz.RecordPlanDraftDeliverableLink{linkStaged}, []planningbiz.RecordPlanDraftDeliverableLink{linkLive}, true),
	}

	merged, changed := mergeRecordPlanDraftCells([]recordPlanDraftCell{prior}, []planningbiz.RecordPlanDraftEdit{scopedRevert},
		map[string]planningbiz.RecordPlanRow{rowID: {ID: rowID, Kind: "task"}}, nil,
		map[string]planningbiz.RecordPlanDraftEdit{rowID: joined(&edgesLive, linkLive)})
	if !changed || len(merged) != 1 || !sameRecordPlanDraftEdit(merged[0].Edit, prior.Edit) {
		t.Fatalf("base-only scoped revert was lost or modified a hidden pending value: %+v", merged)
	}
	if !sameRecordPlanDraftEdit(merged[0].Base, joined(&edgesLive, linkLive)) ||
		sameRecordPlanDraftEdit(prior.Base, merged[0].Base) {
		t.Fatalf("scoped revert did not rebase just the visible stored values: %+v", merged[0].Base)
	}
	if visible := values.projectDeliverableEdit(rowID, merged[0].Edit.Deliverables, merged[0].Base.Deliverables); visible != nil ||
		!slices.Equal(scope.visibleDependencyList(*merged[0].Edit.Dependencies), scope.visibleDependencyList(*merged[0].Base.Dependencies)) {
		t.Fatalf("the reverted visible value still appears in the projection: %+v", visible)
	}
}

func TestDraftHiddenOnlySetBaseDoesNotChangeScopedReplacement(t *testing.T) {
	const rowID = "record:anchor"
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	old := planningbiz.PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningmodel.TaskDependencyFinishToStart}
	current := planningbiz.PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningmodel.TaskDependencyFinishToFinish}
	hiddenBase := planningbiz.PlanActivityDependency{PredecessorID: "hidden-base", Kind: planningmodel.TaskDependencyFinishToStart}
	hiddenDraft := planningbiz.PlanActivityDependency{PredecessorID: "hidden-staged", Kind: planningmodel.TaskDependencyFinishToStart}
	scope := visibleRecordPlanDraftScope{endpoints: map[string]planningbiz.RecordPlanRow{"visible-predecessor": {Kind: "task"}}}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{rowID: {record: workitemmodel.Record{ID: "anchor"}}},
		links:   map[workitemmodel.Link]bool{deliverableRelationLink(port, "anchor", "visible-old"): true, deliverableRelationLink(port, "anchor", "visible-live"): true},
	}
	makeEdit := func(edges []planningbiz.PlanActivityDependency, targets []string) planningbiz.RecordPlanDraftEdit {
		return planningbiz.RecordPlanDraftEdit{RowID: rowID, Dependencies: &edges,
			Deliverables: &planningbiz.RecordPlanDraftDeliverables{Links: []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: targets}}}}
	}
	prior := recordPlanDraftCell{
		Edit: makeEdit([]planningbiz.PlanActivityDependency{hiddenDraft, old}, []string{"hidden-staged", "visible-old"}),
		Base: makeEdit([]planningbiz.PlanActivityDependency{hiddenBase, old}, []string{"hidden-base", "visible-old"}),
	}
	live := makeEdit([]planningbiz.PlanActivityDependency{hiddenBase, current}, []string{"hidden-base", "visible-live"})
	for _, test := range []struct {
		name   string
		edge   planningbiz.PlanActivityDependency
		target string
		delta  bool
	}{{"submit live set", current, "visible-live", false}, {"restage old visible set", old, "visible-old", true}} {
		t.Run(test.name, func(t *testing.T) {
			run := func(hidden bool) planningbiz.RecordPlanDraftEdit {
				t.Helper()
				cells := []recordPlanDraftCell{}
				kept := live
				if hidden {
					cells, kept = append(cells, prior), prior.Edit
				}
				edit := makeEdit(
					scope.scopedDependencies([]planningbiz.PlanActivityDependency{test.edge}, *kept.Dependencies),
					values.scopedTargets(rowID, port, []string{test.target}, kept.Deliverables.Links[0].TargetIDs),
				)
				if hidden {
					edit.RebasedBase = &planningbiz.RecordPlanDraftRebasedBase{
						Dependencies: scope.dependencyBaseForEdit(prior, *live.Dependencies, []planningbiz.PlanActivityDependency{test.edge}, false),
						Links: values.linkBasesForEdit(rowID, live.Deliverables.Links, prior.Base.Deliverables.Links,
							prior.Edit.Deliverables.Links, edit.Deliverables.Links, false),
					}
				}
				merged, _ := mergeRecordPlanDraftCells(cells, []planningbiz.RecordPlanDraftEdit{edit},
					map[string]planningbiz.RecordPlanRow{rowID: {ID: rowID, Kind: "task"}}, nil, map[string]planningbiz.RecordPlanDraftEdit{rowID: live})
				if len(merged) == 0 {
					if hidden {
						t.Fatal("scoped replacement erased the hidden draft")
					}
					return planningbiz.RecordPlanDraftEdit{}
				}
				cell := merged[0]
				if hidden && (!slices.Contains(*cell.Edit.Dependencies, hiddenDraft) || !slices.Contains(*cell.Base.Dependencies, hiddenBase) ||
					!slices.Contains(cell.Edit.Deliverables.Links[0].TargetIDs, "hidden-staged") ||
					!slices.Contains(cell.Base.Deliverables.Links[0].TargetIDs, "hidden-base")) {
					t.Fatalf("hidden pending or base content was overwritten: %+v", cell)
				}
				result := planningbiz.RecordPlanDraftEdit{Deliverables: values.projectDeliverableEdit(rowID, cell.Edit.Deliverables, cell.Base.Deliverables)}
				before := scope.visibleDependencyList(*cell.Base.Dependencies)
				after := scope.visibleDependencyList(*cell.Edit.Dependencies)
				if !sameRecordPlanDraftDependencies(&before, &after) {
					result.Dependencies = &after
				}
				return result
			}
			plain, mixed := run(false), run(true)
			if !sameRecordPlanDraftEdit(plain, mixed) || plain.HasDetails() != test.delta {
				t.Fatalf("hidden pending set changed the visible deltas: simple %+v, mixed %+v", plain, mixed)
			}
		})
	}
}
