package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"ones.local/backend/internal/store"
)

func (s service) tenantPermissionGroups(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.TenantPermissionGroups(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) tenantPermissionGroup(ctx kratoshttp.Context, actor store.Principal) error {
	group, err := s.storage.TenantPermissionGroup(ctx, actor, ctx.Vars().Get("groupId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func (s service) createTenantPermissionGroup(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readPermissionGroupCreate(ctx)
	if !ok {
		return nil
	}
	group, err := s.storage.CreateTenantPermissionGroup(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, group)
}

func (s service) updateTenantPermissionGroup(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readPermissionGroupUpdate(ctx)
	if !ok {
		return nil
	}
	group, err := s.storage.UpdateTenantPermissionGroup(ctx, actor, ctx.Vars().Get("groupId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func readPermissionGroupCreate(ctx kratoshttp.Context) (store.CreateTenantPermissionGroupInput, bool) {
	input, ok := readJSONWithValidator[store.CreateTenantPermissionGroupInput](ctx, maxRecordValueJSONBody, validateConfigurationJSON)
	if !ok || !checkPermissionGroupDepartmentIDs(ctx, input.DepartmentIDs) {
		return store.CreateTenantPermissionGroupInput{}, false
	}
	return input, true
}

func readPermissionGroupUpdate(ctx kratoshttp.Context) (store.UpdateTenantPermissionGroupInput, bool) {
	input, ok := readJSONWithValidator[struct {
		Revision      int64     `json:"revision"`
		Name          string    `json:"name"`
		Active        *bool     `json:"active"`
		MemberIDs     []string  `json:"memberIds"`
		DepartmentIDs *[]string `json:"departmentIds"`
	}](ctx, maxRecordValueJSONBody, validateConfigurationJSON)
	if !ok {
		return store.UpdateTenantPermissionGroupInput{}, false
	}
	if input.Revision < 1 || input.Active == nil || input.MemberIDs == nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_permission_group_update", "supply the current revision, group name, active flag and full member ID list")
		return store.UpdateTenantPermissionGroupInput{}, false
	}
	if !checkPermissionGroupDepartmentIDs(ctx, input.DepartmentIDs) {
		return store.UpdateTenantPermissionGroupInput{}, false
	}
	return store.UpdateTenantPermissionGroupInput{
		Revision: input.Revision, Name: input.Name, Active: *input.Active, MemberIDs: input.MemberIDs, DepartmentIDs: input.DepartmentIDs,
	}, true
}

func checkPermissionGroupDepartmentIDs(ctx kratoshttp.Context, ids *[]string) bool {
	if ids == nil {
		return true
	}
	if validPermissionGroupDepartmentIDs(*ids) {
		return true
	}
	_ = writeError(ctx, http.StatusBadRequest, "invalid_permission_group_departments", "supply at most 1000 distinct canonical lowercase department UUIDs")
	return false
}

func validPermissionGroupDepartmentIDs(ids []string) bool {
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

func (s service) spacePermissionGroups(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.SpacePermissionGroups(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) projectPermissionGroups(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ProjectPermissionGroups(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}
