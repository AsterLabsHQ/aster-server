package api

import (
	"encoding/json"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) tenantMembers(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.TenantMembers(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.TenantMember{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.TenantMember]{Items: items})
}

func (s service) tenantMember(ctx kratoshttp.Context, actor store.Principal) error {
	member, err := s.storage.TenantMember(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (s service) createTenantMember(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateTenantMemberInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, true, nil, "nickname")
	})
	if !ok {
		return nil
	}
	if input.Subject != "" {
		if s.memberOIDC == nil {
			return writeError(ctx, http.StatusConflict, "member_oidc_unavailable", "enterprise sign-in is not configured")
		}
		input.Issuer = s.memberOIDC.Issuer()
	}
	member, err := s.storage.CreateTenantMember(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/tenant/members/"+url.PathEscape(member.ID))
	return ctx.JSON(http.StatusCreated, member)
}

func (s service) setTenantMemberActive(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		Active *bool `json:"active"`
	}](ctx)
	if !ok {
		return nil
	}
	if input.Active == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_member_state", "supply the active flag")
	}
	member, err := s.storage.SetTenantMemberActive(ctx, actor, ctx.Vars().Get("memberId"), *input.Active)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (s service) updateTenantMemberProfile(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.UpdateTenantMemberProfileInput](ctx, maxJSONBody, validateTenantMemberProfileJSON)
	if !ok {
		return nil
	}
	member, err := s.storage.UpdateTenantMemberProfile(ctx, actor, ctx.Vars().Get("memberId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func validateTenantMemberProfileJSON(raw []byte) error {
	return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		if name == "profile" {
			return validateObjectMembers(value, true, nil, "name", "employeeno", "jobtitle",
				"employmenttype", "workemail", "workphone")
		}
		return nil
	})
}
