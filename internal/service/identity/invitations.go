package identity

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) tenantInvitations(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown invitation query parameter")
		}
	}
	limit, cursor, ok := h.hooks.ReadPage(ctx, values, 512)
	if !ok {
		return nil
	}
	page, err := h.service.TenantInvitations(ctx, actor, identitybiz.TenantInvitationListQuery{Limit: limit, Cursor: cursor})
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) createTenantInvitations(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[identitybiz.CreateTenantInvitationsInput](h, ctx)
	if !ok {
		return nil
	}
	items, err := h.service.CreateTenantInvitations(ctx, actor, requestID, h.hooks.AccountOrigin, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if items == nil {
		items = []identitybiz.TenantInvitation{}
	}
	return ctx.JSON(http.StatusCreated, itemList[identitybiz.TenantInvitation]{Items: items})
}

func (h *Handler) resendTenantInvitation(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	item, err := h.service.ResendTenantInvitation(ctx, actor, requestID, h.hooks.AccountOrigin, ctx.Vars().Get("invitationId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *Handler) revokeTenantInvitation(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	if err := h.service.RevokeTenantInvitation(ctx, actor, requestID, ctx.Vars().Get("invitationId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) inspectAccountInvitation(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err == nil {
		_, err = h.accountSite(ctx)
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[struct {
		Token string `json:"token"`
	}](h, ctx)
	if !ok {
		return nil
	}
	info, err := h.service.InspectInvitation(ctx, input.Token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, info)
}

func (h *Handler) accountInvitations(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, false)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	items, err := h.service.AccountInvitations(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) acceptAccountInvitation(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	accepted, err := h.service.AcceptAccountInvitation(ctx, raw, requestID, ctx.Vars().Get("invitationId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, accepted)
}

func (h *Handler) declineAccountInvitation(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if err := h.service.DeclineAccountInvitation(ctx, raw, requestID, ctx.Vars().Get("invitationId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
