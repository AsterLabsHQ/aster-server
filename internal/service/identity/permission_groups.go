package identity

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func (h *Handler) tenantPermissionGroups(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.TenantPermissionGroups(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) tenantPermissionGroup(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	group, err := h.service.TenantPermissionGroup(ctx, actor, ctx.Vars().Get("groupId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func (h *Handler) createTenantPermissionGroup(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := ReadPermissionGroupCreate(ctx, h.hooks.ReadPermissionGroupJSON, h.hooks.WriteError)
	if !ok {
		return nil
	}
	group, err := h.service.CreateTenantPermissionGroup(ctx, actor, requestID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, group)
}

func (h *Handler) updateTenantPermissionGroup(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := ReadPermissionGroupUpdate(ctx, h.hooks.ReadPermissionGroupJSON, h.hooks.WriteError)
	if !ok {
		return nil
	}
	group, err := h.service.UpdateTenantPermissionGroup(ctx, actor, requestID, ctx.Vars().Get("groupId"), input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

// ReadPermissionGroupCreate parses the shared tenant and space permission group input.
func ReadPermissionGroupCreate(ctx kratoshttp.Context,
	readJSON func(kratoshttp.Context, any) bool,
	writeError func(kratoshttp.Context, int, string, string) error,
) (identitybiz.CreateTenantPermissionGroupInput, bool) {
	var input identitybiz.CreateTenantPermissionGroupInput
	if !readJSON(ctx, &input) || !checkPermissionGroupDepartmentIDs(ctx, input.DepartmentIDs, writeError) {
		return identitybiz.CreateTenantPermissionGroupInput{}, false
	}
	return input, true
}

// ReadPermissionGroupUpdate requires a full revisioned membership state.
func ReadPermissionGroupUpdate(ctx kratoshttp.Context,
	readJSON func(kratoshttp.Context, any) bool,
	writeError func(kratoshttp.Context, int, string, string) error,
) (identitybiz.UpdateTenantPermissionGroupInput, bool) {
	var input struct {
		Revision      int64     `json:"revision"`
		Name          string    `json:"name"`
		Active        *bool     `json:"active"`
		MemberIDs     []string  `json:"memberIds"`
		DepartmentIDs *[]string `json:"departmentIds"`
	}
	if !readJSON(ctx, &input) {
		return identitybiz.UpdateTenantPermissionGroupInput{}, false
	}
	if input.Revision < 1 || input.Active == nil || input.MemberIDs == nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_permission_group_update", "supply the current revision, group name, active flag and full member ID list")
		return identitybiz.UpdateTenantPermissionGroupInput{}, false
	}
	if !checkPermissionGroupDepartmentIDs(ctx, input.DepartmentIDs, writeError) {
		return identitybiz.UpdateTenantPermissionGroupInput{}, false
	}
	return identitybiz.UpdateTenantPermissionGroupInput{
		Revision: input.Revision, Name: input.Name, Active: *input.Active, MemberIDs: input.MemberIDs, DepartmentIDs: input.DepartmentIDs,
	}, true
}

func checkPermissionGroupDepartmentIDs(ctx kratoshttp.Context, ids *[]string, writeError func(kratoshttp.Context, int, string, string) error) bool {
	if ids == nil || ValidPermissionGroupDepartmentIDs(*ids) {
		return true
	}
	_ = writeError(ctx, http.StatusBadRequest, "invalid_permission_group_departments", "supply at most 1000 distinct canonical lowercase department UUIDs")
	return false
}

// ValidPermissionGroupDepartmentIDs checks the canonical ID format, uniqueness and limit.
func ValidPermissionGroupDepartmentIDs(ids []string) bool {
	if len(ids) > 1000 {
		return false
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if _, duplicate := seen[id]; duplicate || err != nil || parsed.String() != id {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}
