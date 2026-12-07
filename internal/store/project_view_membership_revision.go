package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/viewskit"
)

// ProjectViewMembershipRevision binds one caller's editable fixed membership.
type ProjectViewMembershipRevision = viewskit.ProjectViewMembershipRevision

func ValidProjectViewMembershipRevision(revision ProjectViewMembershipRevision) bool {
	return viewskit.ValidProjectViewMembershipRevision(revision)
}

func fixedViewAddAuthorityRequired() error {
	return &Error{Status: 403, Code: "fixed_view_add_authority_required",
		Message: "向固定范围视图添加工作项需要当前租户管理员及项目直接管理员权限"}
}

func (projection projectViewSettingsProjection) commandMetadata(ctx context.Context, view *SavedView) error {
	if err := projection.metadata(ctx, view); err != nil {
		return err
	}
	return projectViewMembershipMetadata(ctx, projection.access, view)
}

func projectViewMembershipMetadata(ctx context.Context, access recordAccess, view *SavedView) error {
	if view.Scope != viewScopeFixed || !view.CanEdit {
		return nil
	}
	revision, err := projectViewMembershipRevision(ctx, access, *view)
	if err != nil {
		return err
	}
	view.MembershipRevision = revision
	if access.admin {
		denied := fixedViewAddAuthorityRequired()
		err := requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, false, denied)
		if err != nil && !errors.Is(err, denied) {
			return err
		}
		view.CanAddFixedMembers = err == nil
	}
	return nil
}

func projectViewMembershipRevision(ctx context.Context, access recordAccess, view SavedView) (ProjectViewMembershipRevision, error) {
	members, err := projectViewVisibleFixedMembers(ctx, access, view, authzsql.NotDeleted, true)
	if err != nil {
		return "", err
	}
	// A complete project reader may bind the exact row version, including
	// visible administrative changes and visible ABA. Scoped removers bind
	// only the current readable edge identities, including a visible re-add.
	// Private edge identities cannot affect the proof.
	var rowRevision int64
	if access.admin {
		rowRevision = view.Revision
	}
	payload, err := json.Marshal(struct {
		Settings    ProjectViewSettingsRevision
		Members     json.RawMessage
		RowRevision int64 `json:",omitempty"`
	}{view.SettingsRevision, members, rowRevision})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-membership:v1\x00"), payload...))
	return ProjectViewMembershipRevision(hex.EncodeToString(sum[:])), nil
}
