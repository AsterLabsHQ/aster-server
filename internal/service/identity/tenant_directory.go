package identity

import (
	"encoding/json"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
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
	input, ok := readJSONWithValidator[identitybiz.CreateTenantMemberInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, true, nil, "nickname")
	})
	if !ok {
		return nil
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
	input, ok := readJSONWithValidator[identitybiz.UpdateTenantMemberProfileInput](h, ctx, h.hooks.JSONBodyLimit, h.validateTenantMemberProfileJSON)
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
