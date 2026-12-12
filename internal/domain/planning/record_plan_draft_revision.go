package planning

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"ones.local/backend/internal/contracts/planningcontract"
)

func (draft recordPlanDraftAccess) visibleRevision(edits []RecordPlanDraftEdit, pin *planningcontract.TaskTemplateOwnerNodeWorkflow) (RecordPlanDraftRevision, error) {
	if len(edits) == 0 {
		edits = []RecordPlanDraftEdit{}
	}
	actor := draft.access.actor
	memberID := actorMemberID(actor)
	installationID := ""
	if actor.IsApplication() {
		installationID = actor.InstallationID()
	}
	view := struct {
		Contract       string
		TenantID       string
		ProjectID      string
		RecordID       string
		MemberID       string
		InstallationID string
		NodeWorkflow   *planningcontract.TaskTemplateOwnerNodeWorkflow
		Changes        []RecordPlanDraftEdit
	}{
		Contract:       "record-plan-draft-visible-v1",
		TenantID:       draft.access.tenantID(),
		ProjectID:      draft.access.projectID,
		RecordID:       draft.root.ID,
		MemberID:       memberID,
		InstallationID: installationID,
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
