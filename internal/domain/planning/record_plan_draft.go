package planning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/workitemkit"
)

// RecordPlanDraftDeliverables holds staged field and link deliverable edits in a plan draft.
type RecordPlanDraftDeliverables struct {
	Fields map[string]json.RawMessage       `json:"fields,omitempty"`
	Links  []RecordPlanDraftDeliverableLink `json:"links,omitempty"`
}

// RecordPlanDraftDeliverableLink holds one relation port's staged target IDs in a plan draft.
type RecordPlanDraftDeliverableLink struct {
	configmodel.ProjectPlanDeliverableRelation
	TargetIDs []string `json:"targetIds"`
}

// RecordPlanDraftEdit holds staged edits for one plan row in a shared plan draft.
type RecordPlanDraftEdit struct {
	RowID           string                       `json:"rowId"`
	Dates           *RecordPlanDraftDates        `json:"dates,omitempty"`
	Estimate        *RecordPlanDraftEstimate     `json:"estimate,omitempty"`
	PlannedDuration *RecordPlanPlannedDuration   `json:"plannedDuration,omitempty"`
	Assignees       *[]string                    `json:"assignees,omitempty"`
	Dependencies    *[]PlanActivityDependency    `json:"dependencies,omitempty"`
	Deliverables    *RecordPlanDraftDeliverables `json:"deliverables,omitempty"`
	Revert          []string                     `json:"revert,omitempty"`

	rebasedBase *recordPlanDraftRebasedBase
}

// RecordPlanDraft is the caller-scoped view of a work item's shared plan draft.
type RecordPlanDraft struct {
	Revision                RecordPlanDraftRevision `json:"revision"`
	CanEdit                 bool                    `json:"canEdit"`
	CanPublish              bool                    `json:"canPublish"`
	CanReset                bool                    `json:"canReset"`
	Changes                 []RecordPlanDraftEdit   `json:"changes"`
	DeliverableTargetTitles map[string]string       `json:"deliverableTargetTitles,omitempty"`
}

// SaveRecordPlanDraftInput stages or reverts row edits on a shared plan draft.
type SaveRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
	Changes  []RecordPlanDraftEdit   `json:"changes"`
}

// ResetRecordPlanDraftInput clears all staged cells of a shared plan draft.
type ResetRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
}

// PreviewRecordPlanDraftInput previews publishing a shared plan draft.
type PreviewRecordPlanDraftInput struct {
	Revision  RecordPlanDraftRevision `json:"revision"`
	Direction string                  `json:"direction,omitempty"`
}

// PublishRecordPlanDraftInput publishes a previewed shared plan draft.
type PublishRecordPlanDraftInput struct {
	PreviewRecordPlanDraftInput
	PreviewHash    string                         `json:"previewHash"`
	CreateBaseline *CreateRecordPlanBaselineInput `json:"createBaseline,omitempty"`
}

// RecordPlanDraftDifference reports before/after detail edits in a draft preview.
type RecordPlanDraftDifference struct {
	Before RecordPlanDraftEdit `json:"before"`
	After  RecordPlanDraftEdit `json:"after"`
}

// RecordPlanDraftPreview reports calculated schedule and detail changes for a draft.
type RecordPlanDraftPreview struct {
	Revision RecordPlanDraftRevision     `json:"revision"`
	Changes  []RecordPlanDraftDifference `json:"changes,omitempty"`
	RecordPlanSchedulePreview
}

// RecordPlanDraftPublishResult reports the committed result of publishing a draft.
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
	access         planAccess
	root           workitemkit.Record
	flow           *workitemkit.RecordFlowSnapshot
	configRevision int64
	canEdit        bool
	canReset       bool
	canPublish     bool
}

// RecordPlanDraft returns the caller-scoped view of a work item's shared plan draft.
func (s *Service) RecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string) (RecordPlanDraft, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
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

// SaveRecordPlanDraft stages or reverts edits on a work item's shared plan draft.
func (s *Service) SaveRecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string, input SaveRecordPlanDraftInput) (RecordPlanDraft, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	edits, err := normalizeRecordPlanDraftEdits(input.Changes)
	if err != nil || !input.Revision.Valid() {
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
func (s *Service) ResetRecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string, input ResetRecordPlanDraftInput) (RecordPlanDraft, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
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

// PreviewRecordPlanDraft computes the preview hash, schedule changes, and detail diffs for publishing a draft.
func (s *Service) PreviewRecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string, input PreviewRecordPlanDraftInput) (RecordPlanDraftPreview, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	if !input.valid() {
		return RecordPlanDraftPreview{}, invalidRecordPlanDraft()
	}
	var result RecordPlanDraftPreview
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, func(draft recordPlanDraftAccess) error {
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
			return invalidRecordPlanDraft()
		}
		snapshot, err := draft.snapshot(txCtx, head, input.Direction)
		if err != nil {
			return err
		}
		proposal, err := draft.preview(txCtx, snapshot, head, input.Direction, "")
		if err != nil {
			return err
		}
		result = RecordPlanDraftPreview{
			Revision: state.revision,
			Changes:  head.detailDifferences(),
			RecordPlanSchedulePreview: RecordPlanSchedulePreview{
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

// PublishRecordPlanDraft verifies the preview hash and commits all staged draft edits atomically.
func (s *Service) PublishRecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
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
			refreshedRoot, err := findRecord(ctx, draft.access.tx, actor.TenantID(), projectID, recordID)
			if err != nil {
				return err
			}
			summary, err := createRecordPlanBaselineInTx(ctx, draft.access, draft.configRevision, refreshedRoot, *input.CreateBaseline)
			if err != nil {
				return err
			}
			createdBaseline = &summary
		}
		result = RecordPlanDraftPublishResult{
			Revision:                      revision,
			Baseline:                      createdBaseline,
			RecordPlanScheduleApplyResult: applied.RecordPlanScheduleApplyResult,
		}
		return draft.access.appendEvent(ctx, planningkit.RecordPlanDraftPublishedEvent, "work_item_plan", recordID, head.revision+1, map[string]any{
			"draftRevision": head.revision, "planRevision": result.PlanRevision, "recordRevision": result.RecordRevision, "changedCount": result.ChangedCount,
		})
	})
	return result, err
}

func (input PreviewRecordPlanDraftInput) valid() bool {
	return input.Revision.Valid() && (input.Direction == "" || input.Direction == "forward" || input.Direction == "backward")
}

func invalidRecordPlanDraft() error {
	return invalid("invalid_record_plan_draft", "须提供有效的计划表草稿修订和活动修改")
}

func recordPlanDraftEditForbidden() error {
	return forbidden("record_plan_draft_edit_forbidden", "当前身份无权编辑计划表草稿")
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

func (draft recordPlanDraftAccess) response(edits []RecordPlanDraftEdit, pin *planningkit.TaskTemplateOwnerNodeWorkflow) (RecordPlanDraft, error) {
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
