package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectViewAccess(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	access, err := s.storage.ProjectViewAccess(ctx, actor, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (s service) updateProjectViewAccess(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ViewAccessInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateViewAccessJSON(raw, "project", true)
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	vars := ctx.Vars()
	access, err := s.storage.UpdateProjectViewAccess(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func validateViewAccessJSON(raw []byte, defaultMode string, allowRevision bool) error {
	properties := []string{"mode", "grants", "groupGrants"}
	if allowRevision {
		properties = append(properties, "revision")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var settings struct {
		Mode        string            `json:"mode"`
		Grants      []json.RawMessage `json:"grants"`
		GroupGrants []json.RawMessage `json:"groupGrants"`
	}
	if json.Unmarshal(raw, &settings) != nil || settings.Grants == nil || len(settings.Grants)+len(settings.GroupGrants) > 200 ||
		(settings.Mode != defaultMode && settings.Mode != "restricted") {
		return errors.New("supply a view access mode and up to 200 member and permission group grants combined")
	}
	if err := validateViewAccessGrants(settings.Grants, "memberId"); err != nil {
		return err
	}
	return validateViewAccessGrants(settings.GroupGrants, "groupId")
}

func validateViewAccessGrants(grants []json.RawMessage, idProperty string) error {
	seen := make(map[string]struct{}, len(grants))
	for _, rawGrant := range grants {
		if err := validateObjectProperties(rawGrant, idProperty, "role"); err != nil {
			return err
		}
		var grant map[string]string
		if err := json.Unmarshal(rawGrant, &grant); err != nil {
			return err
		}
		id, role := grant[idProperty], grant["role"]
		if !validIdentifier(id) || (role != "viewer" && role != "collaborator") {
			return errors.New("supply a valid view access grant identifier and role")
		}
		if _, ok := seen[id]; ok {
			return errors.New("duplicate view access grant identifier")
		}
		seen[id] = struct{}{}
	}
	return nil
}
