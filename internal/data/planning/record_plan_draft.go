package planning

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

type recordPlanDraftHead struct {
	revision int64
	cells    []recordPlanDraftCell
}

type recordPlanDraftAccess struct {
	authorization  authz.Context[sql.Tx]
	access         planAccess
	root           workitemmodel.Record
	flow           *workitemmodel.RecordFlowSnapshot
	configRevision int64
	canEdit        bool
	canReset       bool
	canPublish     bool
}

// RecordPlanDraft returns the caller-scoped view of a work item's shared plan draft.
func (s *Service) RecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string) (planningbiz.RecordPlanDraft, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	var result planningbiz.RecordPlanDraft
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, !actor.IsApplication(), func(draft recordPlanDraftAccess) error {
		if !draft.canEdit {
			var err error
			result, err = draft.response(nil, nil)
			return err
		}
		state, err := draft.loadDraftState(ctx, false)
		if err != nil {
			return err
		}
		result, err = draft.response(state.edits, state.scope.pin)
		if err != nil {
			return err
		}
		return draft.loadDeliverableTargetTitles(ctx, &result)
	})
	return result, err
}

// SaveRecordPlanDraft stages or reverts edits on a work item's shared plan draft.
func (s *Service) SaveRecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.SaveRecordPlanDraftInput) (planningbiz.RecordPlanDraft, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	edits, err := normalizeRecordPlanDraftEdits(input.Changes)
	if err != nil || !input.Revision.Valid() {
		if err == nil {
			err = planningbiz.InvalidRecordPlanDraft()
		}
		return planningbiz.RecordPlanDraft{}, err
	}
	var result planningbiz.RecordPlanDraft
	err = s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, savePlanDraft, func(ctx context.Context, draft recordPlanDraftAccess, state recordPlanDraftState) error {
		edits, details, err := draft.prepareVisibleDraftEdits(ctx, state.scope, state.head.cells, edits)
		if err != nil {
			return err
		}
		touched := make([]string, 0, len(edits))
		for _, edit := range edits {
			touched = append(touched, edit.RowID)
		}
		cells, changed := mergeRecordPlanDraftCells(state.head.cells, edits, state.scope.rows, state.scope.pin, details)
		if changed {
			visible, err := draft.projectVisibleDraftEdits(ctx, state.scope, cells)
			if err != nil {
				return err
			}
			if err := requireDistinctDraftDeliverableSlots(state.scope.rows, visible); err != nil {
				return err
			}
			if err := draft.persistDraftCells(ctx, state.head.revision, cells, touched, state.scope.pin); err != nil {
				return err
			}
			state, err = draft.loadDraftState(ctx, false)
			if err != nil {
				return err
			}
		}
		result, err = draft.response(state.edits, state.scope.pin)
		if err != nil {
			return err
		}
		return draft.loadDeliverableTargetTitles(ctx, &result)
	})
	return result, err
}

// ResetRecordPlanDraft clears all staged edits on a work item's shared plan draft.
func (s *Service) ResetRecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.ResetRecordPlanDraftInput) (planningbiz.RecordPlanDraft, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	var result planningbiz.RecordPlanDraft
	err := s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, resetPlanDraft, func(ctx context.Context, draft recordPlanDraftAccess, state recordPlanDraftState) error {
		if len(state.head.cells) != 0 {
			if err := draft.persistDraftCells(ctx, state.head.revision, nil, nil, nil); err != nil {
				return err
			}
		}
		var err error
		result, err = draft.response(nil, state.scope.pin)
		return err
	})
	return result, err
}

// PreviewRecordPlanDraft computes the preview hash, schedule changes, and detail diffs for publishing a draft.
func (s *Service) PreviewRecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.PreviewRecordPlanDraftInput) (planningbiz.RecordPlanDraftPreview, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !input.Valid() {
		return planningbiz.RecordPlanDraftPreview{}, planningbiz.InvalidRecordPlanDraft()
	}
	var result planningbiz.RecordPlanDraftPreview
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, false, func(draft recordPlanDraftAccess) error {
		if err := draft.requireDraftAdminCommand("record_plan_draft.preview", recordPlanDraftEditForbidden()); err != nil {
			return err
		}
		txCtx, err := authorizePlanTopologyForCommand(ctx, draft.access.tx, actor, false, recordPlanDraftEditForbidden())
		if err != nil {
			return err
		}
		state, err := draft.loadDraftState(txCtx, true)
		if err != nil {
			return err
		}
		if err := state.requireRevision(input.Revision); err != nil {
			return err
		}
		head := state.head
		if len(head.cells) == 0 {
			return planningbiz.InvalidRecordPlanDraft()
		}
		snapshot, err := draft.snapshot(txCtx, head, input.Direction)
		if err != nil {
			return err
		}
		proposal, err := draft.preview(txCtx, snapshot, head, input.Direction, "")
		if err != nil {
			return err
		}
		result = planningbiz.RecordPlanDraftPreview{
			Revision: state.revision,
			Changes:  head.detailDifferences(),
			RecordPlanSchedulePreview: planningbiz.RecordPlanSchedulePreview{
				PreviewHash:      proposal.hash,
				Items:            proposal.items,
				CalendarRevision: snapshot.calendar.Revision,
				RecordRevision:   snapshot.root.Revision,
				PlanRevision:     snapshot.settings.Revision,
			},
		}
		return nil
	})
	return result, err
}

func recordPlanDraftEditForbidden() error {
	return forbidden("record_plan_draft_edit_forbidden", "当前身份无权编辑计划表草稿")
}

func (state recordPlanDraftState) requireRevision(expected planningbiz.RecordPlanDraftRevision) error {
	if state.revision != expected {
		return staleRecordPlanDraftRevision()
	}
	return nil
}

func staleRecordPlanDraftRevision() error {
	return conflict("stale_record_plan_draft_revision", "共享草稿已更新，请重新读取草稿")
}

func (draft recordPlanDraftAccess) response(edits []planningbiz.RecordPlanDraftEdit, pin *planningmodel.TaskTemplateOwnerNodeWorkflow) (planningbiz.RecordPlanDraft, error) {
	revision, err := draft.visibleRevision(edits, pin)
	if err != nil {
		return planningbiz.RecordPlanDraft{}, err
	}
	if edits == nil {
		edits = []planningbiz.RecordPlanDraftEdit{}
	}
	return planningbiz.RecordPlanDraft{Revision: revision, CanEdit: draft.canEdit, CanPublish: draft.canPublish, CanReset: draft.canReset, Changes: edits}, nil
}

func (head recordPlanDraftHead) edits() []planningbiz.RecordPlanDraftEdit {
	edits := make([]planningbiz.RecordPlanDraftEdit, 0, len(head.cells))
	for _, cell := range head.cells {
		edits = append(edits, cell.Edit)
	}
	return edits
}
