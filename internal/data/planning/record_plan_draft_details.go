package planning

import (
	"context"
	"errors"
	"net/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func unavailableRecordPlanDraftDetails(err error) bool {
	var domain *errs.Error
	return errors.As(err, &domain) && (domain.Code == "record_plan_schedule_incomplete_scope" ||
		domain.Status == http.StatusForbidden || domain.Status == http.StatusNotFound)
}

func (draft recordPlanDraftAccess) readDetails(ctx context.Context, snapshot recordPlanScheduleSnapshot,
	edits []planningbiz.RecordPlanDraftEdit, validate bool) (map[string]planningbiz.RecordPlanDraftEdit, error) {
	var details map[string]planningbiz.RecordPlanDraftEdit
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for _, edit := range edits {
		if !edit.HasDetails() {
			continue
		}
		row, exists := rows[edit.RowID]
		if !exists {
			return nil, incompleteRecordPlanScheduleScope()
		}
		current := planningbiz.RecordPlanDraftEdit{RowID: edit.RowID}
		if edit.Assignees != nil {
			members, err := draft.readDraftAssignees(ctx, row)
			if err != nil {
				return nil, err
			}
			if validate {
				if err := draft.validateDraftAssignees(ctx, row, *edit.Assignees); err != nil {
					return nil, err
				}
			}
			members = append([]string{}, members...)
			current.Assignees = &members
		}
		if edit.Dependencies != nil {
			if err := draft.validateDraftDependencyRefs(ctx, snapshot, row, *edit.Dependencies); err != nil {
				return nil, err
			}
			dependencies, err := draft.loadDraftDependencies(ctx, snapshot, row)
			if err != nil {
				return nil, err
			}
			dependencies = append([]planningbiz.PlanActivityDependency{}, dependencies...)
			current.Dependencies = &dependencies
		}
		if edit.Deliverables != nil {
			value, err := draft.readDraftDeliverables(ctx, row, edit.Deliverables, validate)
			if err != nil {
				return nil, err
			}
			current.Deliverables = value
		}
		if details == nil {
			details = make(map[string]planningbiz.RecordPlanDraftEdit)
		}
		details[edit.RowID] = current
	}
	return details, nil
}

func (head recordPlanDraftHead) detailDifferences() []planningbiz.RecordPlanDraftDifference {
	var differences []planningbiz.RecordPlanDraftDifference
	for _, cell := range head.cells {
		if cell.Edit.HasDetails() {
			differences = append(differences, planningbiz.RecordPlanDraftDifference{
				Before: recordPlanDraftDetailsOnly(cell.Edit.RowID, cell.Base),
				After:  recordPlanDraftDetailsOnly(cell.Edit.RowID, cell.Edit),
			})
		}
	}
	return differences
}

func recordPlanDraftDetailsOnly(rowID string, edit planningbiz.RecordPlanDraftEdit) planningbiz.RecordPlanDraftEdit {
	return planningbiz.RecordPlanDraftEdit{RowID: rowID, Assignees: edit.Assignees, Dependencies: edit.Dependencies, Deliverables: edit.Deliverables}
}

func (draft recordPlanDraftAccess) publishDetails(ctx context.Context, snapshot recordPlanScheduleSnapshot,
	edits []planningbiz.RecordPlanDraftEdit, proposal recordPlanDraftProposal, result *recordPlanScheduleWriteResult) error {
	if len(proposal.details) == 0 {
		return nil
	}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	if err := draft.applyDraftDependencies(ctx, proposal.dependencies); err != nil {
		return err
	}
	if err := draft.applyDraftWorkItemEdits(ctx, rows, edits); err != nil {
		return err
	}
	if err := draft.reconcileDraftDependencies(ctx, proposal.dependencies); err != nil {
		return err
	}
	root, err := findRecord(ctx, draft.access.tx, draft.access.tenantID(), draft.access.projectID, draft.root.ID)
	if err != nil {
		return err
	}
	settings, err := loadRecordPlanSettings(ctx, draft.access.tx, draft.access.tenantID(), draft.access.projectID, draft.root.ID)
	if err != nil {
		return err
	}
	changed := make(map[string]bool, len(proposal.items)+len(proposal.details))
	for _, item := range proposal.items {
		if item.Changed {
			changed[item.RowID] = true
		}
	}
	for rowID := range proposal.details {
		changed[rowID] = true
	}
	result.ChangedCount, result.RecordRevision, result.PlanRevision = len(changed), root.Revision, settings.Revision
	return nil
}
