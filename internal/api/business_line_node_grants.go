package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxBusinessLineNodeGrantsJSONBody = 64 << 10

func (s service) spaceBusinessLineNodeGrants(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.SpaceBusinessLineNodeGrants(ctx, actor, vars.Get("spaceId"), vars.Get("businessLineId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) replaceSpaceBusinessLineNodeGrants(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ReplaceBusinessLineNodeGrantsInput](ctx, maxBusinessLineNodeGrantsJSONBody, validateBusinessLineNodeGrantsJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.ReplaceSpaceBusinessLineNodeGrants(ctx, actor, vars.Get("spaceId"), vars.Get("businessLineId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateBusinessLineNodeGrantsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "grants"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !nonnegativeJSONRevision(fields["revision"]) {
		return errors.New("supply a nonnegative node-grants revision")
	}
	var grants []json.RawMessage
	if json.Unmarshal(fields["grants"], &grants) != nil || grants == nil || len(grants) > 200 {
		return errors.New("supply an array of up to 200 node grants")
	}
	members := make(map[string]bool, len(grants))
	for _, entry := range grants {
		if err := validateObjectProperties(entry, "memberId", "role", "includeDescendants"); err != nil {
			return err
		}
		var grant store.BusinessLineNodeGrant
		if json.Unmarshal(entry, &grant) != nil || !validIdentifier(grant.MemberID) || members[grant.MemberID] ||
			(grant.Role != "admin" && grant.Role != "super_admin") {
			return errors.New("supply a unique member identifier and a supported node-grant role")
		}
		members[grant.MemberID] = true
	}
	return nil
}
