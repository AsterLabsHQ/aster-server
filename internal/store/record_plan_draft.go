package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type RecordPlanDraft struct {
	Revision                int64                 `json:"revision"`
	CanEdit                 bool                  `json:"canEdit"`
	CanPublish              bool                  `json:"canPublish"`
	CanReset                bool                  `json:"canReset"`
	Changes                 []RecordPlanDraftEdit `json:"changes"`
	ChangesUnavailable      bool                  `json:"changesUnavailable,omitempty"`
	DeliverableTargetTitles map[string]string     `json:"deliverableTargetTitles,omitempty"`
}

type SaveRecordPlanDraftInput struct {
	Revision int64                 `json:"revision"`
	Changes  []RecordPlanDraftEdit `json:"changes"`
}

type ResetRecordPlanDraftInput struct {
	Revision int64 `json:"revision"`
}

type PreviewRecordPlanDraftInput struct {
	Revision  int64  `json:"revision"`
	Direction string `json:"direction,omitempty"`
}

type PublishRecordPlanDraftInput struct {
	PreviewRecordPlanDraftInput
	PreviewHash    string                         `json:"previewHash"`
	CreateBaseline *CreateRecordPlanBaselineInput `json:"createBaseline,omitempty"`
}

type RecordPlanDraftPreview struct {
	Revision int64                       `json:"revision"`
	Changes  []RecordPlanDraftDifference `json:"changes,omitempty"`
	RecordPlanSchedulePreview
}

type RecordPlanDraftDifference struct {
	Before RecordPlanDraftEdit `json:"before"`
	After  RecordPlanDraftEdit `json:"after"`
}

type RecordPlanDraftPublishResult struct {
	Revision int64                      `json:"revision"`
	Baseline *RecordPlanBaselineSummary `json:"baseline,omitempty"`
	RecordPlanScheduleApplyResult
}

type recordPlanDraftHead struct {
	revision int64
	cells    []recordPlanDraftCell
}

type recordPlanDraftAccess struct {
	access         recordAccess
	root           Record
	flow           *recordFlowSnapshot
	configRevision int64
	canEdit        bool
	canPublish     bool
}

func (s *Store) RecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanDraft, error) {
	var result RecordPlanDraft
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, func(draft recordPlanDraftAccess) error {
		if !draft.canEdit {
			result = draft.response(recordPlanDraftHead{})
			return nil
		}
		head, err := draft.loadHead(ctx)
		if err != nil {
			return err
		}
		if len(head.cells) != 0 {
			snapshot, err := draft.snapshot(ctx, head, "")
			if err == nil {
				_, err = draft.readDetails(ctx, snapshot, head.edits(), false)
			}
			if err != nil {
				if unavailableRecordPlanDraftDetails(err) {
					result = draft.response(recordPlanDraftHead{revision: head.revision})
					result.ChangesUnavailable = true
					result.CanReset = draft.access.admin
					return nil
				}
				return err
			}
		}
		result = draft.response(head)
		return draft.loadDeliverableTargetTitles(ctx, &result)
	})
	return result, err
}

func (s *Store) SaveRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input SaveRecordPlanDraftInput) (RecordPlanDraft, error) {
	edits, err := normalizeRecordPlanDraftEdits(input.Changes)
	if err != nil || input.Revision < 0 {
		if err == nil {
			err = invalidRecordPlanDraft()
		}
		return RecordPlanDraft{}, err
	}
	var result RecordPlanDraft
	err = s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, false, func(draft recordPlanDraftAccess, head recordPlanDraftHead) error {
		snapshot, err := draft.snapshot(ctx, head, "")
		if err != nil {
			return err
		}
		rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
		if _, err := draft.readDetails(ctx, snapshot, head.edits(), false); err != nil {
			return err
		}
		var pin *taskTemplateOwnerNodeWorkflow
		for _, edit := range edits {
			row, exists := rows[edit.RowID]
			if !exists {
				return incompleteRecordPlanScheduleScope()
			}
			if err := draft.requireEdit(ctx, row, edit.PlannedDuration != nil); err != nil {
				return err
			}
			if row.Kind == "node" && pin == nil {
				current, err := loadTaskTemplateOwnerNodeWorkflow(ctx, draft.access, draft.root.ID)
				if err != nil {
					return err
				}
				pin = &current
			}
		}
		details, err := draft.readDetails(ctx, snapshot, edits, true)
		if err != nil {
			return err
		}
		cells, changed := mergeRecordPlanDraftCells(head.cells, edits, rows, pin, details)
		if changed {
			head.revision++
			head.cells = cells
			if err := requireDistinctDraftDeliverableSlots(rows, head.edits()); err != nil {
				return err
			}
			if err := draft.storeHead(ctx, head); err != nil {
				return err
			}
		}
		result = draft.response(head)
		return draft.loadDeliverableTargetTitles(ctx, &result)
	})
	return result, err
}

func (s *Store) ResetRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input ResetRecordPlanDraftInput) (RecordPlanDraft, error) {
	var result RecordPlanDraft
	err := s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, false, func(draft recordPlanDraftAccess, head recordPlanDraftHead) error {
		if len(head.cells) != 0 {
			if !draft.access.admin {
				snapshot, err := draft.snapshot(ctx, head, "")
				if err == nil {
					_, err = draft.readDetails(ctx, snapshot, head.edits(), false)
				}
				if err != nil {
					if unavailableRecordPlanDraftDetails(err) {
						return recordPlanDraftEditForbidden()
					}
					return err
				}
			}
			head = recordPlanDraftHead{revision: head.revision + 1}
			if err := draft.storeHead(ctx, head); err != nil {
				return err
			}
		}
		result = draft.response(head)
		return nil
	})
	return result, err
}

func (s *Store) PreviewRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PreviewRecordPlanDraftInput) (RecordPlanDraftPreview, error) {
	if !input.valid() {
		return RecordPlanDraftPreview{}, invalidRecordPlanDraft()
	}
	var result RecordPlanDraftPreview
	err := s.readRecordPlanDraft(ctx, actor, projectID, recordID, func(draft recordPlanDraftAccess) error {
		if !draft.canEdit {
			return recordPlanDraftEditForbidden()
		}
		head, err := draft.loadHead(ctx)
		if err != nil {
			return err
		}
		if err := head.requireRevision(input.Revision); err != nil {
			return err
		}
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
		result = RecordPlanDraftPreview{Revision: head.revision, Changes: head.detailDifferences(), RecordPlanSchedulePreview: RecordPlanSchedulePreview{
			PreviewHash: proposal.hash, Items: proposal.items, CalendarRevision: snapshot.calendar.Revision,
			RecordRevision: snapshot.root.Revision, PlanRevision: snapshot.settings.Revision,
		}}
		return nil
	})
	return result, err
}

func (s *Store) PublishRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error) {
	decoded, err := hex.DecodeString(input.PreviewHash)
	if !input.valid() || err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != input.PreviewHash {
		return RecordPlanDraftPublishResult{}, invalidRecordPlanDraft()
	}
	var result RecordPlanDraftPublishResult
	err = s.writeRecordPlanDraft(ctx, actor, projectID, recordID, input.Revision, true, func(draft recordPlanDraftAccess, head recordPlanDraftHead) error {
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
		next := recordPlanDraftHead{revision: head.revision + 1}
		if err := draft.storeHead(ctx, next); err != nil {
			return err
		}
		var createdBaseline *RecordPlanBaselineSummary
		if input.CreateBaseline != nil {
			refreshedRoot, err := findRecord(ctx, draft.access.tx, actor.TenantID, projectID, recordID)
			if err != nil {
				return err
			}
			summary, err := createRecordPlanBaselineInTx(ctx, draft.access, draft.configRevision, refreshedRoot, *input.CreateBaseline)
			if err != nil {
				return err
			}
			createdBaseline = &summary
		}
		result = RecordPlanDraftPublishResult{Revision: next.revision, Baseline: createdBaseline, RecordPlanScheduleApplyResult: applied.RecordPlanScheduleApplyResult}
		return appendEvent(ctx, draft.access.tx, actor, projectID, "work_item.plan_published",
			eventResource{Type: "work_item_plan", ID: recordID, Revision: next.revision}, map[string]any{
				"draftRevision": head.revision, "planRevision": result.PlanRevision, "recordRevision": result.RecordRevision, "changedCount": result.ChangedCount,
			})
	})
	return result, err
}

func (input PreviewRecordPlanDraftInput) valid() bool {
	return input.Revision >= 0 && (input.Direction == "" || input.Direction == "forward" || input.Direction == "backward")
}

func invalidRecordPlanDraft() error {
	return invalid("invalid_record_plan_draft", "须提供有效的计划表草稿修订和活动修改")
}

func (head recordPlanDraftHead) requireRevision(expected int64) error {
	if head.revision != expected {
		return staleRecordPlanDraftRevision()
	}
	return nil
}

func staleRecordPlanDraftRevision() error {
	return conflict("stale_record_plan_draft_revision", "共享草稿已更新，请重新读取草稿")
}

func (draft recordPlanDraftAccess) response(head recordPlanDraftHead) RecordPlanDraft {
	return RecordPlanDraft{Revision: head.revision, CanEdit: draft.canEdit, CanPublish: draft.canPublish, CanReset: draft.canEdit, Changes: head.edits()}
}

func (head recordPlanDraftHead) edits() []RecordPlanDraftEdit {
	edits := make([]RecordPlanDraftEdit, 0, len(head.cells))
	for _, cell := range head.cells {
		edits = append(edits, cell.Edit)
	}
	return edits
}

func (draft recordPlanDraftAccess) loadHead(ctx context.Context) (recordPlanDraftHead, error) {
	var head recordPlanDraftHead
	var raw []byte
	err := draft.access.tx.QueryRowContext(ctx, `SELECT revision, cells FROM record_plan_drafts
		WHERE (tenant_id,project_id,record_id) = ($1,$2,$3)`, draft.access.actor.TenantID, draft.access.projectID, draft.root.ID).Scan(&head.revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return head, nil
	}
	if err != nil {
		return head, err
	}
	err = json.Unmarshal(raw, &head.cells)
	return head, err
}

func (draft recordPlanDraftAccess) storeHead(ctx context.Context, head recordPlanDraftHead) error {
	access := draft.access
	cells := head.cells
	if cells == nil {
		cells = []recordPlanDraftCell{}
	}
	data, err := json.Marshal(cells)
	if err != nil {
		return err
	}
	updated, err := access.tx.ExecContext(ctx, `INSERT INTO record_plan_drafts (tenant_id, project_id, record_id, revision, cells)
		VALUES ($1,$2,$3,$4,$5::jsonb)
		ON CONFLICT(tenant_id, project_id, record_id) DO UPDATE SET revision=EXCLUDED.revision, cells=EXCLUDED.cells
		WHERE record_plan_drafts.revision=EXCLUDED.revision-1`, access.actor.TenantID, access.projectID, draft.root.ID, head.revision, string(data))
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleRecordPlanDraftRevision()
	}
	return nil
}
