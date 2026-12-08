package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"ones.local/backend/internal/authz"
)

type RecordPlanDraft struct {
	Revision                RecordPlanDraftRevision `json:"revision"`
	CanEdit                 bool                    `json:"canEdit"`
	CanPublish              bool                    `json:"canPublish"`
	CanReset                bool                    `json:"canReset"`
	Changes                 []RecordPlanDraftEdit   `json:"changes"`
	DeliverableTargetTitles map[string]string       `json:"deliverableTargetTitles,omitempty"`
}

type SaveRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
	Changes  []RecordPlanDraftEdit   `json:"changes"`
}

type ResetRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
}

type PreviewRecordPlanDraftInput struct {
	Revision  RecordPlanDraftRevision `json:"revision"`
	Direction string                  `json:"direction,omitempty"`
}

type PublishRecordPlanDraftInput struct {
	PreviewRecordPlanDraftInput
	PreviewHash    string                         `json:"previewHash"`
	CreateBaseline *CreateRecordPlanBaselineInput `json:"createBaseline,omitempty"`
}

type RecordPlanDraftPreview struct {
	Revision RecordPlanDraftRevision     `json:"revision"`
	Changes  []RecordPlanDraftDifference `json:"changes,omitempty"`
	RecordPlanSchedulePreview
}

type RecordPlanDraftDifference struct {
	Before RecordPlanDraftEdit `json:"before"`
	After  RecordPlanDraftEdit `json:"after"`
}

type RecordPlanDraftPublishResult struct {
	Revision RecordPlanDraftRevision    `json:"revision"`
	Baseline *RecordPlanBaselineSummary `json:"baseline,omitempty"`
	RecordPlanScheduleApplyResult
}

type recordPlanDraftHead struct {
	revision int64
	cells    []recordPlanDraftCell
}

type recordPlanDraftAccess struct {
	authorization  authz.Context
	access         recordAccess
	holidays       RegionalHolidayReader
	root           Record
	flow           *recordFlowSnapshot
	configRevision int64
	canEdit        bool
	canReset       bool
	canPublish     bool
}

func (s *Store) RecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanDraft, error) {
	ctx = s.withWorkItemWriter(ctx)
	var result RecordPlanDraft
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, func(draft recordPlanDraftAccess) error {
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

func (s *Store) SaveRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input SaveRecordPlanDraftInput) (RecordPlanDraft, error) {
	ctx = s.withWorkItemWriter(ctx)
	edits, err := normalizeRecordPlanDraftEdits(input.Changes)
	if err != nil || !input.Revision.valid() {
		if err == nil {
			err = invalidRecordPlanDraft()
		}
		return RecordPlanDraft{}, err
	}
	var result RecordPlanDraft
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
			// Reproject the persisted JSONB with current access for the response.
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

func (s *Store) ResetRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input ResetRecordPlanDraftInput) (RecordPlanDraft, error) {
	ctx = s.withWorkItemWriter(ctx)
	var result RecordPlanDraft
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

func (s *Store) PreviewRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PreviewRecordPlanDraftInput) (RecordPlanDraftPreview, error) {
	ctx = s.withWorkItemWriter(ctx)
	if !input.valid() {
		return RecordPlanDraftPreview{}, invalidRecordPlanDraft()
	}
	var result RecordPlanDraftPreview
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, func(draft recordPlanDraftAccess) error {
		if err := draft.requireDraftAdminCommand("record_plan_draft.preview", recordPlanDraftEditForbidden()); err != nil {
			return err
		}
		ctx, err := authorizePlanTopologyForCommand(ctx, draft.access.tx, actor, false, recordPlanDraftEditForbidden())
		if err != nil {
			return err
		}
		state, err := draft.loadDraftState(ctx, true)
		if err != nil {
			return err
		}
		if err := state.requireRevision(input.Revision); err != nil {
			return err
		}
		head := state.head
		if len(head.cells) == 0 {
			return invalidRecordPlanDraft()
		}
		snapshot, err := draft.snapshot(ctx, head, input.Direction)
		if err != nil {
			return err
		}
		proposal, err := draft.preview(ctx, snapshot, head, input.Direction, "")
		if err != nil {
			return err
		}
		result = RecordPlanDraftPreview{Revision: state.revision, Changes: head.detailDifferences(), RecordPlanSchedulePreview: RecordPlanSchedulePreview{
			PreviewHash: proposal.hash, Items: proposal.items, CalendarRevision: snapshot.calendar.Revision,
			RecordRevision: snapshot.root.Revision, PlanRevision: snapshot.settings.Revision,
		}}
		return nil
	})
	return result, err
}

func (s *Store) PublishRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error) {
	ctx = s.withNotificationWriter(ctx)
	ctx = s.withWorkItemWriter(ctx)
	decoded, err := hex.DecodeString(input.PreviewHash)
	if !input.valid() || err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != input.PreviewHash {
		return RecordPlanDraftPublishResult{}, invalidRecordPlanDraft()
	}
	var result RecordPlanDraftPublishResult
	err = s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, publishPlanDraft, func(ctx context.Context, draft recordPlanDraftAccess, state recordPlanDraftState) error {
		head := state.head
		if len(head.cells) == 0 {
			return invalidRecordPlanDraft()
		}
		snapshot, err := draft.snapshot(ctx, head, input.Direction)
		if err != nil {
			return err
		}
		proposal, err := draft.preview(ctx, snapshot, head, input.Direction, input.PreviewHash)
		if err != nil {
			return err
		}
		applied, err := applyRecordPlanSchedule(ctx, draft.access, draft.configRevision, snapshot, proposal.items)
		if err != nil {
			return err
		}
		if err := draft.publishDetails(ctx, snapshot, head.edits(), proposal, &applied); err != nil {
			return err
		}
		if err := draft.persistDraftCells(ctx, head.revision, nil, nil, nil); err != nil {
			return err
		}
		revision, err := draft.visibleRevision(nil, state.scope.pin)
		if err != nil {
			return err
		}
		var createdBaseline *RecordPlanBaselineSummary
		if input.CreateBaseline != nil {
			refreshedRoot, err := findRecord(ctx, draft.access.tx, actor.TenantID, projectID, recordID)
			if err != nil {
				return err
			}
			summary, err := createRecordPlanBaselineInTx(ctx, draft.access, draft.holidays, draft.configRevision, refreshedRoot, *input.CreateBaseline)
			if err != nil {
				return err
			}
			createdBaseline = &summary
		}
		result = RecordPlanDraftPublishResult{Revision: revision, Baseline: createdBaseline, RecordPlanScheduleApplyResult: applied.RecordPlanScheduleApplyResult}
		return appendEvent(ctx, draft.access.tx, actor, projectID, "work_item.plan_published",
			eventResource{Type: "work_item_plan", ID: recordID, Revision: head.revision + 1}, map[string]any{
				"draftRevision": head.revision, "planRevision": result.PlanRevision, "recordRevision": result.RecordRevision, "changedCount": result.ChangedCount,
			})
	})
	return result, err
}

func (input PreviewRecordPlanDraftInput) valid() bool {
	return input.Revision.valid() && (input.Direction == "" || input.Direction == "forward" || input.Direction == "backward")
}

func invalidRecordPlanDraft() error {
	return invalid("invalid_record_plan_draft", "须提供有效的计划表草稿修订和活动修改")
}

func (state recordPlanDraftState) requireRevision(expected RecordPlanDraftRevision) error {
	if state.revision != expected {
		return staleRecordPlanDraftRevision()
	}
	return nil
}

func staleRecordPlanDraftRevision() error {
	return conflict("stale_record_plan_draft_revision", "共享草稿已更新，请重新读取草稿")
}

func (draft recordPlanDraftAccess) response(edits []RecordPlanDraftEdit, pin *taskTemplateOwnerNodeWorkflow) (RecordPlanDraft, error) {
	revision, err := draft.visibleRevision(edits, pin)
	if err != nil {
		return RecordPlanDraft{}, err
	}
	if edits == nil {
		edits = []RecordPlanDraftEdit{}
	}
	return RecordPlanDraft{Revision: revision, CanEdit: draft.canEdit, CanPublish: draft.canPublish, CanReset: draft.canReset, Changes: edits}, nil
}

func (head recordPlanDraftHead) edits() []RecordPlanDraftEdit {
	edits := make([]RecordPlanDraftEdit, 0, len(head.cells))
	for _, cell := range head.cells {
		edits = append(edits, cell.Edit)
	}
	return edits
}
