package identity

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func (h *Handler) connectionCookieName() string {
	if h.secureCookies {
		return "__Host-ones_sso"
	}
	return "ones_sso"
}

// startConnectionSignIn answers a browser navigation, so a failure returns to
// the sign-in page of the organization with a code.
func (h *Handler) startConnectionSignIn(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	start, err := h.service.StartConnectionSignIn(ctx, site.TenantID, ctx.Vars().Get("connectionId"), site.Origin)
	if err != nil {
		return h.returnToSignIn(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.connectionCookieName(), start.BrowserToken, start.ExpiresAt)
	return redirect(ctx, start.URL)
}

func (h *Handler) completeConnectionSignIn(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	query := ctx.Request().URL.Query()
	input := identitybiz.ConnectionReturn{State: query.Get("state"), Code: query.Get("code"), Error: query.Get("error")}
	if cookies := ctx.Request().CookiesNamed(h.connectionCookieName()); len(cookies) == 1 {
		input.BrowserToken = cookies[0].Value
	}
	h.setMemberCookie(ctx, h.connectionCookieName(), "", time.Unix(1, 0))
	outcome, err := h.service.CompleteConnection(ctx, site.TenantID, ctx.Vars().Get("connectionId"), site.Origin, requestID, input)
	if err != nil {
		return h.returnToSignIn(ctx, requestID, err)
	}
	if outcome.Session == nil {
		return redirect(ctx, "/?"+url.Values{"connection": {outcome.Purpose}}.Encode())
	}
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), outcome.Session.Token, outcome.Session.ExpiresAt)
	h.hooks.ObserveMember(ctx, outcome.Session.TenantID, outcome.Session.MemberID)
	return redirect(ctx, "/")
}

func (h *Handler) returnToSignIn(ctx kratoshttp.Context, requestID string, err error) error {
	public, ok := errs.As(err)
	if !ok || public.Status >= http.StatusInternalServerError {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.hooks.ObserveErrorCode(ctx, public.Code)
	if public.Unwrap() != nil && h.hooks.LogFailure != nil {
		h.hooks.LogFailure(ctx, "organization sign-in failed", requestID, err)
	}
	return redirect(ctx, "/?"+url.Values{"signInError": {public.Code}}.Encode())
}

func (h *Handler) writeConnectionStart(ctx kratoshttp.Context, requestID string, start identitybiz.ConnectionStart, err error) error {
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.connectionCookieName(), start.BrowserToken, start.ExpiresAt)
	return ctx.JSON(http.StatusOK, struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expiresAt"`
	}{start.URL, start.ExpiresAt})
}

func (h *Handler) identityLinks(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.IdentityLinks(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) startIdentityLink(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[struct {
		ConnectionID string `json:"connectionId"`
	}](h, ctx)
	if !ok {
		return nil
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	start, err := h.service.StartIdentityLink(ctx, actor, input.ConnectionID, site.Origin)
	return h.writeConnectionStart(ctx, requestID, start, err)
}

func (h *Handler) removeIdentityLink(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	if err := h.service.RemoveIdentityLink(ctx, actor, requestID, ctx.Vars().Get("connectionId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) identityConnections(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.IdentityConnections(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) identityConnection(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	item, err := h.service.IdentityConnection(ctx, actor, ctx.Vars().Get("connectionId"))
	return h.writeSetting(ctx, requestID, http.StatusOK, item, err)
}

func (h *Handler) writeSetting(ctx kratoshttp.Context, requestID string, status int, value any, err error) error {
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(status, value)
}

func (h *Handler) createIdentityConnection(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	input, ok := readJSON[identitybiz.IdentityConnectionInput](h, ctx)
	if !ok {
		return nil
	}
	item, err := h.service.CreateIdentityConnection(ctx, actor, requestID, token, input)
	return h.writeSetting(ctx, requestID, http.StatusCreated, item, err)
}

func (h *Handler) updateIdentityConnection(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	input, ok := readJSON[identitybiz.IdentityConnectionInput](h, ctx)
	if !ok {
		return nil
	}
	item, err := h.service.UpdateIdentityConnection(ctx, actor, requestID, token, ctx.Vars().Get("connectionId"), input)
	return h.writeSetting(ctx, requestID, http.StatusOK, item, err)
}

func (h *Handler) deleteIdentityConnection(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	if err := h.service.DeleteIdentityConnection(ctx, actor, requestID, token, ctx.Vars().Get("connectionId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) testIdentityConnection(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	start, err := h.service.StartConnectionTest(ctx, actor, token, ctx.Vars().Get("connectionId"), site.Origin)
	return h.writeConnectionStart(ctx, requestID, start, err)
}

func (h *Handler) setIdentityConnectionActive(active bool) func(kratoshttp.Context, authz.Subject, string, string) error {
	return func(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
		item, err := h.service.SetIdentityConnectionActive(ctx, actor, requestID, token, ctx.Vars().Get("connectionId"), active)
		return h.writeSetting(ctx, requestID, http.StatusOK, item, err)
	}
}

func (h *Handler) signInPolicy(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	policy, err := h.service.SignInPolicy(ctx, actor)
	return h.writeSetting(ctx, requestID, http.StatusOK, policy, err)
}

func (h *Handler) updateSignInPolicy(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	input, ok := readJSONWithValidator[identitybiz.SignInPolicyInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		// A policy is replaced as a whole. A client that does not know these
		// fields must not switch enforced SSO off by leaving them out.
		missing := map[string]bool{"ssorequired": true, "emergencymemberids": true, "tokenmaxdays": true}
		if err := h.hooks.ValidateObjectMembers(raw, true, func(name string, _ json.RawMessage) error {
			delete(missing, name)
			return nil
		}, "tokenmaxdays"); err != nil {
			return err
		}
		if len(missing) != 0 {
			return errors.New("the policy must be complete")
		}
		return nil
	})
	if !ok {
		return nil
	}
	policy, err := h.service.UpdateSignInPolicy(ctx, actor, requestID, token, input)
	return h.writeSetting(ctx, requestID, http.StatusOK, policy, err)
}

func (h *Handler) tenantDomains(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.TenantDomains(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) createTenantDomain(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	input, ok := readJSON[struct {
		Domain string `json:"domain"`
	}](h, ctx)
	if !ok {
		return nil
	}
	item, err := h.service.CreateTenantDomain(ctx, actor, requestID, token, input.Domain)
	return h.writeSetting(ctx, requestID, http.StatusCreated, item, err)
}

func (h *Handler) verifyTenantDomain(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	item, err := h.service.VerifyTenantDomain(ctx, actor, requestID, token, ctx.Vars().Get("domain"))
	return h.writeSetting(ctx, requestID, http.StatusOK, item, err)
}

func (h *Handler) deleteTenantDomain(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	if err := h.service.DeleteTenantDomain(ctx, actor, requestID, token, ctx.Vars().Get("domain")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
