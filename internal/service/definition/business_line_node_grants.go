package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const maxBusinessLineNodeGrantsJSONBody = 64 << 10

func (h *Handler) SpaceBusinessLineNodeGrants(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	result, err := h.service.SpaceBusinessLineNodeGrants(ctx, actor, vars.Get("spaceId"), vars.Get("businessLineId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ReplaceSpaceBusinessLineNodeGrants(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	var input definitionbiz.ReplaceBusinessLineNodeGrantsInput
	if !h.hooks.ReadJSON(ctx, maxBusinessLineNodeGrantsJSONBody, h.validateBusinessLineNodeGrantsJSON, &input) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.ReplaceSpaceBusinessLineNodeGrants(ctx, actor, vars.Get("spaceId"), vars.Get("businessLineId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateBusinessLineNodeGrantsJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "revision", "grants"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !h.hooks.NonnegativeJSONRevision(fields["revision"]) {
		return errors.New("supply a nonnegative node-grants revision")
	}
	var grants []json.RawMessage
	if json.Unmarshal(fields["grants"], &grants) != nil || grants == nil || len(grants) > 200 {
		return errors.New("supply an array of up to 200 node grants")
	}
	members := make(map[string]bool, len(grants))
	for _, entry := range grants {
		if err := h.hooks.ValidateObjectProperties(entry, "memberId", "role", "includeDescendants"); err != nil {
			return err
		}
		var grant definitionbiz.BusinessLineNodeGrant
		if json.Unmarshal(entry, &grant) != nil || !h.hooks.ValidIdentifier(grant.MemberID) || members[grant.MemberID] ||
			(grant.Role != "admin" && grant.Role != "super_admin") {
			return errors.New("supply a unique member identifier and a supported node-grant role")
		}
		members[grant.MemberID] = true
	}
	return nil
}
