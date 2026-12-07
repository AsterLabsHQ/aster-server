package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"

	"ones.local/backend/internal/workitemkit"
)

const attachmentFieldKind = "attachment"
const maxRecordAttachments = 20

func parseAttachmentFieldIDs(raw json.RawMessage) ([]string, error) {
	ids, err := parseFieldIDList(raw)
	if err != nil || len(ids) > maxRecordAttachments {
		return nil, invalid("invalid_field_value", "附件字段须为最多 20 个不同附件标识组成的数组")
	}
	return ids, nil
}

func invalidAttachmentReference() error {
	return invalid("invalid_attachment_reference", "附件不可用于此工作项与字段，请重新上传或选择可用附件")
}

// An unavailable pinned attachment cannot accept submissions. A required field may
// use only an unchanged prefill with a proven existing claim at the original slot.
func (scope configScope) checkUnavailableAttachmentSubmission(ctx context.Context, record Record, currentFields map[string]Field,
	input UpdateRecordInput, form *RecordTransitionForm) error {
	if form == nil {
		return nil
	}
	for _, field := range form.Fields {
		if field.Kind != attachmentFieldKind || currentFields[field.ID].Kind == attachmentFieldKind {
			continue
		}
		if _, supplied := input.TransitionValues[field.ID]; supplied {
			return invalidAttachmentReference()
		}
		if !field.Required {
			continue
		}
		if _, changed := input.Values[field.ID]; changed {
			return invalidAttachmentReference()
		}
		ids, err := parseAttachmentFieldIDs(record.Values[field.ID])
		if err != nil || len(ids) == 0 {
			return invalidAttachmentReference()
		}
		var claimed int
		if err := scope.tx.QueryRowContext(ctx, `SELECT count(*) FROM project_attachments
			WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3, $4) AND id = ANY($5::text[])`,
			scope.args(record.ID, field.ID, ids)...).Scan(&claimed); err != nil {
			return err
		}
		if claimed != len(ids) {
			return invalidAttachmentReference()
		}
	}
	return nil
}

// The record write and any attachment claims share the project transaction. Detaching
// a file does not release its claim, so an editor can only reattach it to the original field.
func claimRecordAttachments(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, changedIDs []string) error {
	return updateRecordAttachmentClaims(ctx, tx, actor, projectID, record, changedIDs, false, nil)
}

func updateRecordAttachmentClaims(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record,
	changedIDs []string, preview bool, batchClaims map[string]string,
) error {
	if len(changedIDs) == 0 {
		return nil
	}
	fields, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM field_defs WHERE (tenant_id, project_id, type_id, kind) = ($1, $2, $3, $4)
		AND id = ANY($5::text[]) ORDER BY id`, actor.TenantID, projectID, record.TypeID, attachmentFieldKind, changedIDs)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return invalidAttachmentReference()
	}
	memberID, installationID := actor.MemberID, ""
	if actor.IsApplication() {
		memberID, installationID = "", actor.InstallationID
	}
	var claimWriter workitemkit.AttachmentClaimWriter
	var rowClaims map[string]string
	if batchClaims != nil {
		rowClaims = make(map[string]string)
	}
	for _, fieldID := range fields {
		raw := record.Values[fieldID]
		if raw == nil || recordValueCleared(raw) {
			continue
		}
		ids, err := parseAttachmentFieldIDs(raw)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			continue
		}
		if rowClaims != nil {
			slot := record.ID + "\x00" + fieldID
			for _, id := range ids {
				if previous := batchClaims[id]; previous != "" && previous != slot {
					return invalidAttachmentReference()
				}
				if previous := rowClaims[id]; previous != "" && previous != slot {
					return invalidAttachmentReference()
				}
				rowClaims[id] = slot
			}
		}
		if preview {
			var valid int
			if err := tx.QueryRowContext(ctx, previewRecordAttachmentsSQL,
				actor.TenantID, projectID, record.ID, fieldID, ids, memberID, installationID).Scan(&valid); err != nil {
				return err
			}
			if valid != len(ids) {
				return invalidAttachmentReference()
			}
		} else {
			if claimWriter == nil {
				claimWriter, err = attachmentClaimWriterFrom(ctx)
				if err != nil {
					return err
				}
			}
			if err := claimWriter.ClaimRecordAttachments(ctx, tx, workitemkit.AttachmentClaimInput{
				TenantID:       actor.TenantID,
				ProjectID:      projectID,
				RecordID:       record.ID,
				FieldID:        fieldID,
				AttachmentIDs:  ids,
				MemberID:       memberID,
				InstallationID: installationID,
			}); err != nil {
				return err
			}
		}
	}
	// Publish the reservations only after the entire row has passed preview.
	maps.Copy(batchClaims, rowClaims)
	return nil
}

const stagedRecordAttachmentClaimableSQL = `record_id IS NULL AND expires_at > clock_timestamp()
	AND (uploader_member_id = NULLIF($6, '') OR uploader_installation_id = NULLIF($7, ''))`

const previewRecordAttachmentsSQL = `SELECT count(*) FROM project_attachments
WHERE (tenant_id, project_id) = ($1, $2) AND id = ANY($5::text[])
	AND ((record_id, field_id) = ($3, $4) OR (` + stagedRecordAttachmentClaimableSQL + `))`
