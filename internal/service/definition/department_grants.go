package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

// Budget for two 1,000-entry arrays, including escaped UUIDs.
const maxSpaceDepartmentGrantsJSONBody = 1 << 19

func (h *Handler) SpaceDepartmentGrants(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	grants, err := h.service.SpaceDepartmentGrants(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, grants)
}

func (h *Handler) ReplaceSpaceDepartmentGrants(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.SpaceDepartmentGrantsInput](h, ctx, maxSpaceDepartmentGrantsJSONBody, h.validateSpaceDepartmentGrantsJSON)
	if !ok {
		return nil
	}
	if input.Revision < 0 || !h.hooks.ValidPermissionGroupDepartmentIDs(input.AdminDepartmentIDs) || !h.hooks.ValidPermissionGroupDepartmentIDs(input.MemberDepartmentIDs) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_department_grants", "supply a nonnegative revision and at most 1000 distinct canonical lowercase department UUIDs per group")
	}
	grants, err := h.service.ReplaceSpaceDepartmentGrants(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, grants)
}

func (h *Handler) validateSpaceDepartmentGrantsJSON(raw []byte) error {
	required := 0
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		switch name {
		case "revision", "adminDepartmentIds", "memberDepartmentIds":
			required++
			return nil
		default:
			return errors.New("unknown system user group department property")
		}
	})
	if err == nil && required != 3 {
		return errors.New("expected revision, adminDepartmentIds and memberDepartmentIds")
	}
	return err
}
