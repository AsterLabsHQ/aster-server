package search

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

// RecentSearchItemRef identifies a work item, view, or dashboard to record in
// the member's recent search history.
type RecentSearchItemRef struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

func (ref RecentSearchItemRef) Validate() error {
	badRef := errs.Invalid("invalid_recent_item", "请选择有效的工作项、视图或看板")
	if ref.ProjectID != "" && !ConfigIdentifier.MatchString(ref.ProjectID) {
		return badRef
	}
	switch ref.Kind {
	case "work_item":
		if ref.ProjectID != "" && platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	case "view":
		if ConfigIdentifier.MatchString(ref.ID) {
			return nil
		}
	case "dashboard":
		if platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	}
	return badRef
}
