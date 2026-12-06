package identity

import (
	"encoding/json"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	domain "ones.local/backend/internal/domain/identity"
)

func (h *Handler) tenantMembers(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.TenantMembers(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) tenantMember(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	member, err := h.service.TenantMember(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) createTenantMember(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSONWithValidator[domain.CreateTenantMemberInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, true, nil, "nickname")
	})
	if !ok {
		return nil
	}
	if input.Subject != "" {
		if h.memberOIDC == nil {
			return h.hooks.WriteError(ctx, http.StatusConflict, "member_oidc_unavailable", "enterprise sign-in is not configured")
		}
		input.Issuer = h.memberOIDC.Issuer()
	}
	member, err := h.service.CreateTenantMember(ctx, actor, requestID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/tenant/members/"+url.PathEscape(member.ID))
	return ctx.JSON(http.StatusCreated, member)
}

func (h *Handler) setTenantMemberActive(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[struct {
		Active *bool `json:"active"`
	}](h, ctx)
	if !ok {
		return nil
	}
	if input.Active == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_member_state", "supply the active flag")
	}
	member, err := h.service.SetTenantMemberActive(ctx, actor, requestID, ctx.Vars().Get("memberId"), *input.Active)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) updateTenantMemberProfile(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSONWithValidator[domain.UpdateTenantMemberProfileInput](h, ctx, h.hooks.JSONBodyLimit, h.validateTenantMemberProfileJSON)
	if !ok {
		return nil
	}
	member, err := h.service.UpdateTenantMemberProfile(ctx, actor, requestID, ctx.Vars().Get("memberId"), input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) validateTenantMemberProfileJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		if name == "profile" {
			return h.hooks.ValidateObjectMembers(value, true, nil, "name", "employeeno", "jobtitle",
				"employmenttype", "workemail", "workphone")
		}
		return nil
	})
}
