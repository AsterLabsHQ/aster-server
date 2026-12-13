package planning

import (
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestRecordPlanDraftCellsRetainFirstLiveValues(t *testing.T) {
	const rowID = "record:task"
	ten, zero, seven := 10, 0, 7
	rows := map[string]planningbiz.RecordPlanRow{
		rowID: {ID: rowID, Schedule: &planningbiz.Schedule{StartDate: "2027-01-11", DueDate: "2027-01-12", EstimateMinutes: &ten}},
	}
	firstDates := planningbiz.RecordPlanDraftDates{StartDate: "2027-01-13", DueDate: "2027-01-14"}
	cells, changed := mergeRecordPlanDraftCells(nil, []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Dates: &firstDates}}, rows, nil, nil)
	if !changed || len(cells) != 1 || cells[0].Base.Estimate != nil || cells[0].Edit.Estimate != nil {
		t.Fatalf("inserting dates captured unrelated fields: %+v", cells)
	}
	row := rows[rowID]
	row.Schedule.EstimateMinutes = &seven
	if err := requireLiveRecordPlanDraftBases(cells, rows, nil); err != nil {
		t.Fatal(err)
	}
	cells, changed = mergeRecordPlanDraftCells(cells, []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &zero}}}, rows, nil, nil)
	if !changed || *cells[0].Base.Estimate.Minutes != seven || *cells[0].Edit.Estimate.Minutes != zero || *cells[0].Edit.Dates != firstDates {
		t.Fatalf("adding a zero estimate replaced a staged date or captured the wrong base: %+v", cells)
	}
	row.Schedule.DueDate = "2027-01-13"
	laterDates := planningbiz.RecordPlanDraftDates{StartDate: "2027-01-14", DueDate: "2027-01-15"}
	cells, changed = mergeRecordPlanDraftCells(cells, []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Dates: &laterDates}}, rows, nil, nil)
	if !changed || *cells[0].Edit.Dates != laterDates || cells[0].Base.Dates.DueDate != "2027-01-12" || requireLiveRecordPlanDraftBases(cells, rows, nil) == nil {
		t.Fatalf("editing a staged date lost the original conflict fence: %+v", cells)
	}
	cells, changed = mergeRecordPlanDraftCells(cells, []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Revert: []string{planningbiz.PlanDraftDates}}}, rows, nil, nil)
	if !changed || cells[0].Edit.Dates != nil || cells[0].Base.Dates != nil || requireLiveRecordPlanDraftBases(cells, rows, nil) != nil {
		t.Fatalf("dropping the conflicting date did not preserve the other draft cell: %+v", cells)
	}
	cells, changed = mergeRecordPlanDraftCells(cells, []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &seven}}}, rows, nil, nil)
	if !changed || len(cells) != 0 {
		t.Fatalf("a cell matching live state should be dropped: %+v", cells)
	}
}
