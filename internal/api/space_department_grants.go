package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/store"
)

// Budget for two 1,000-entry arrays, including escaped UUIDs.
const maxSpaceDepartmentGrantsJSONBody = 1 << 19

func (s service) spaceDepartmentGrants(ctx kratoshttp.Context, actor store.Principal) error {
	grants, err := s.storage.SpaceDepartmentGrants(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, grants)
}

func (s service) replaceSpaceDepartmentGrants(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.SpaceDepartmentGrantsInput](ctx, maxSpaceDepartmentGrantsJSONBody, validateSpaceDepartmentGrantsJSON)
	if !ok {
		return nil
	}
	if input.Revision < 0 || !identityapi.ValidPermissionGroupDepartmentIDs(input.AdminDepartmentIDs) || !identityapi.ValidPermissionGroupDepartmentIDs(input.MemberDepartmentIDs) {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_department_grants", "supply a nonnegative revision and at most 1000 distinct canonical lowercase department UUIDs per group")
	}
	grants, err := s.storage.ReplaceSpaceDepartmentGrants(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, grants)
}

func validateSpaceDepartmentGrantsJSON(raw []byte) error {
	required := 0
	err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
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
