package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// RecordPlanDraftRevision is a compare token for the caller's current draft
// projection. Internal publication and audit sequencing uses the database revision.
type RecordPlanDraftRevision string

func (revision RecordPlanDraftRevision) valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

func (draft recordPlanDraftAccess) visibleRevision(edits []RecordPlanDraftEdit, pin *taskTemplateOwnerNodeWorkflow) (RecordPlanDraftRevision, error) {
	if len(edits) == 0 {
		edits = []RecordPlanDraftEdit{}
	}
	actor := draft.access.actor
	view := struct {
		Contract       string
		TenantID       string
		ProjectID      string
		RecordID       string
		MemberID       string
		InstallationID string
		NodeWorkflow   *taskTemplateOwnerNodeWorkflow
		Changes        []RecordPlanDraftEdit
	}{
		Contract:       "record-plan-draft-visible-v1",
		TenantID:       actor.TenantID,
		ProjectID:      draft.access.projectID,
		RecordID:       draft.root.ID,
		MemberID:       actor.MemberID,
		InstallationID: actor.InstallationID,
		NodeWorkflow:   pin,
		Changes:        edits,
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(raw)
	return RecordPlanDraftRevision(hex.EncodeToString(hash[:])), nil
}
