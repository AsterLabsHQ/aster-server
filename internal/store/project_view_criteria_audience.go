package store

import "ones.local/backend/internal/definitionkit/configengine"

const (
	projectViewCriteriaReaders = configengine.ProjectViewCriteriaReaders
	projectViewCriteriaAdmins  = configengine.ProjectViewCriteriaAdmins
)

func projectViewMayQuery(view SavedView, directAdmin bool) bool {
	switch view.Visibility {
	case "private":
		return view.CriteriaAudience == ""
	case "shared":
		return view.CriteriaAudience == projectViewCriteriaReaders ||
			(view.CriteriaAudience == projectViewCriteriaAdmins && directAdmin)
	default:
		return false
	}
}

// View lookup still checks the live view ACL. Eligibility to execute the
// stored definition depends only on its declared audience and caller role.
func requireProjectViewQueryAudience(view SavedView, directAdmin bool) error {
	if projectViewMayQuery(view, directAdmin) {
		return nil
	}
	return &Error{Status: 403, Code: "project_view_query_forbidden", Message: "当前成员无权执行此视图的查询"}
}
