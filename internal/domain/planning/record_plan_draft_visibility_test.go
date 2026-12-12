package planning

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
)

func TestDraftVisibleDeliverableEditsAreIndependent(t *testing.T) {
	const row = "node:anchor:review"
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{row: {record: workitemcontract.Record{ID: "anchor"}}},
		fields:  map[string]map[string]bool{row: {"public": true}},
		links:   map[workitemcontract.Link]bool{deliverableRelationLink(port, "anchor", "public-old"): true, deliverableRelationLink(port, "anchor", "public-new"): true},
	}
	base := &RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"public": json.RawMessage(`"old"`), "secret": json.RawMessage(`"private"`)},
		Links:  []RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"public-old", "secret-old"}}},
	}
	hiddenOnly := &RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"public": json.RawMessage(`"old"`), "secret": json.RawMessage(`"changed"`)},
		Links:  []RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"public-old", "secret-new"}}},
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
	scope := visibleRecordPlanDraftScope{endpoints: map[string]RecordPlanRow{visible: {ID: visible, Kind: "task"}}}
	visibleEdge := PlanActivityDependency{PredecessorID: visible, Kind: planningcontract.TaskDependencyFinishToStart}
	hiddenEdge := PlanActivityDependency{PredecessorID: hidden, Kind: planningcontract.TaskDependencyFinishToFinish}
	projected := scope.visibleDependencyList([]PlanActivityDependency{hiddenEdge, visibleEdge})
	if len(projected) != 1 || projected[0] != visibleEdge || scope.rowIDs() == nil {
		t.Fatalf("dependency visibility was tied to editing or included an unreadable edge: %v", projected)
	}
	kept := scope.scopedDependencies(nil, []PlanActivityDependency{visibleEdge, hiddenEdge})
	if len(kept) != 1 || kept[0] != hiddenEdge {
		t.Fatalf("clearing the visible dependencies lost the hidden edge: %v", kept)
	}
}

func TestDraftScopedRevertRebasesOnlyVisibleBase(t *testing.T) {
	const rowID = "record:anchor"
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	visibleOld := PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningcontract.TaskDependencyFinishToStart}
	visibleLive := PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningcontract.TaskDependencyFinishToFinish}
	hiddenLive := PlanActivityDependency{PredecessorID: "hidden-live", Kind: planningcontract.TaskDependencyFinishToStart}
	hiddenDraft := PlanActivityDependency{PredecessorID: "hidden-staged", Kind: planningcontract.TaskDependencyFinishToStart}
	scope := visibleRecordPlanDraftScope{endpoints: map[string]RecordPlanRow{"visible-predecessor": {Kind: "task"}}}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{rowID: {record: workitemcontract.Record{ID: "anchor"}}},
		links:   map[workitemcontract.Link]bool{deliverableRelationLink(port, "anchor", "visible-old"): true, deliverableRelationLink(port, "anchor", "visible-live"): true},
	}
	edgesBefore := []PlanActivityDependency{hiddenLive, visibleOld}
	edgesLive := []PlanActivityDependency{hiddenLive, visibleLive}
	edgesStaged := []PlanActivityDependency{hiddenDraft, visibleLive}
	linkBefore := RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-live", "visible-old"}}
	linkLive := RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-live", "visible-live"}}
	linkStaged := RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: []string{"hidden-staged", "visible-live"}}
	joined := func(edges *[]PlanActivityDependency, link RecordPlanDraftDeliverableLink) RecordPlanDraftEdit {
		return RecordPlanDraftEdit{RowID: rowID, Dependencies: edges,
			Deliverables: &RecordPlanDraftDeliverables{Links: []RecordPlanDraftDeliverableLink{link}}}
	}
	prior := recordPlanDraftCell{Edit: joined(&edgesStaged, linkStaged), Base: joined(&edgesBefore, linkBefore)}
	if scope.dependencyBaseForEdit(prior, edgesLive, []PlanActivityDependency{visibleOld}, false) != nil ||
		len(values.linkBasesForEdit(rowID, []RecordPlanDraftDeliverableLink{linkLive}, []RecordPlanDraftDeliverableLink{linkBefore},
			[]RecordPlanDraftDeliverableLink{linkStaged}, []RecordPlanDraftDeliverableLink{linkBefore}, false)) != 0 {
		t.Fatal("a normal replacement would overwrite the base of an already-visible staged edit")
	}
	scopedRevert := prior.Edit
	scopedRevert.rebasedBase = &recordPlanDraftRebasedBase{
		dependencies: scope.dependencyBaseForEdit(prior, edgesLive, []PlanActivityDependency{visibleLive}, true),
		links: values.linkBasesForEdit(rowID, []RecordPlanDraftDeliverableLink{linkLive}, []RecordPlanDraftDeliverableLink{linkBefore},
			[]RecordPlanDraftDeliverableLink{linkStaged}, []RecordPlanDraftDeliverableLink{linkLive}, true),
	}

	merged, changed := mergeRecordPlanDraftCells([]recordPlanDraftCell{prior}, []RecordPlanDraftEdit{scopedRevert},
		map[string]RecordPlanRow{rowID: {ID: rowID, Kind: "task"}}, nil,
		map[string]RecordPlanDraftEdit{rowID: joined(&edgesLive, linkLive)})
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
	old := PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningcontract.TaskDependencyFinishToStart}
	current := PlanActivityDependency{PredecessorID: "visible-predecessor", Kind: planningcontract.TaskDependencyFinishToFinish}
	hiddenBase := PlanActivityDependency{PredecessorID: "hidden-base", Kind: planningcontract.TaskDependencyFinishToStart}
	hiddenDraft := PlanActivityDependency{PredecessorID: "hidden-staged", Kind: planningcontract.TaskDependencyFinishToStart}
	scope := visibleRecordPlanDraftScope{endpoints: map[string]RecordPlanRow{"visible-predecessor": {Kind: "task"}}}
	values := visibleDraftValues{
		anchors: map[string]planDeliverableAnchor{rowID: {record: workitemcontract.Record{ID: "anchor"}}},
		links:   map[workitemcontract.Link]bool{deliverableRelationLink(port, "anchor", "visible-old"): true, deliverableRelationLink(port, "anchor", "visible-live"): true},
	}
	makeEdit := func(edges []PlanActivityDependency, targets []string) RecordPlanDraftEdit {
		return RecordPlanDraftEdit{RowID: rowID, Dependencies: &edges,
			Deliverables: &RecordPlanDraftDeliverables{Links: []RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: targets}}}}
	}
	prior := recordPlanDraftCell{
		Edit: makeEdit([]PlanActivityDependency{hiddenDraft, old}, []string{"hidden-staged", "visible-old"}),
		Base: makeEdit([]PlanActivityDependency{hiddenBase, old}, []string{"hidden-base", "visible-old"}),
	}
	live := makeEdit([]PlanActivityDependency{hiddenBase, current}, []string{"hidden-base", "visible-live"})
	for _, test := range []struct {
		name   string
		edge   PlanActivityDependency
		target string
		delta  bool
	}{{"submit live set", current, "visible-live", false}, {"restage old visible set", old, "visible-old", true}} {
		t.Run(test.name, func(t *testing.T) {
			run := func(hidden bool) RecordPlanDraftEdit {
				t.Helper()
				cells := []recordPlanDraftCell{}
				kept := live
				if hidden {
					cells, kept = append(cells, prior), prior.Edit
				}
				edit := makeEdit(
					scope.scopedDependencies([]PlanActivityDependency{test.edge}, *kept.Dependencies),
					values.scopedTargets(rowID, port, []string{test.target}, kept.Deliverables.Links[0].TargetIDs),
				)
				if hidden {
					edit.rebasedBase = &recordPlanDraftRebasedBase{
						dependencies: scope.dependencyBaseForEdit(prior, *live.Dependencies, []PlanActivityDependency{test.edge}, false),
						links: values.linkBasesForEdit(rowID, live.Deliverables.Links, prior.Base.Deliverables.Links,
							prior.Edit.Deliverables.Links, edit.Deliverables.Links, false),
					}
				}
				merged, _ := mergeRecordPlanDraftCells(cells, []RecordPlanDraftEdit{edit},
					map[string]RecordPlanRow{rowID: {ID: rowID, Kind: "task"}}, nil, map[string]RecordPlanDraftEdit{rowID: live})
				if len(merged) == 0 {
					if hidden {
						t.Fatal("scoped replacement erased the hidden draft")
					}
					return RecordPlanDraftEdit{}
				}
				cell := merged[0]
				if hidden && (!slices.Contains(*cell.Edit.Dependencies, hiddenDraft) || !slices.Contains(*cell.Base.Dependencies, hiddenBase) ||
					!slices.Contains(cell.Edit.Deliverables.Links[0].TargetIDs, "hidden-staged") ||
					!slices.Contains(cell.Base.Deliverables.Links[0].TargetIDs, "hidden-base")) {
					t.Fatalf("hidden pending or base content was overwritten: %+v", cell)
				}
				result := RecordPlanDraftEdit{Deliverables: values.projectDeliverableEdit(rowID, cell.Edit.Deliverables, cell.Base.Deliverables)}
				before := scope.visibleDependencyList(*cell.Base.Dependencies)
				after := scope.visibleDependencyList(*cell.Edit.Dependencies)
				if !sameRecordPlanDraftDependencies(&before, &after) {
					result.Dependencies = &after
				}
				return result
			}
			plain, mixed := run(false), run(true)
			if !sameRecordPlanDraftEdit(plain, mixed) || plain.hasDetails() != test.delta {
				t.Fatalf("hidden pending set changed the visible deltas: simple %+v, mixed %+v", plain, mixed)
			}
		})
	}
}
