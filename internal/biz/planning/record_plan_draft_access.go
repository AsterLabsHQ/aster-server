package planning

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

func ValidateRecordPlanDraftWriter(actor Actor, revision RecordPlanDraftRevision) error {
	if !revision.Valid() {
		return InvalidRecordPlanDraft()
	}
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return InvalidApplicationToken()
		}
		return Missing("project_not_found", "项目不存在或无法访问")
	}
	return nil
}
