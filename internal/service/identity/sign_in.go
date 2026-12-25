package identity

import (
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

const (
	organizationEnterPath = "/open/v1/auth/enter"
	accountEnterPath      = "/open/v1/account/enter"
	completeEnterPath     = "/open/v1/auth/enter:complete"
)

func (h *Handler) browserCookieName() string {
	if h.secureCookies {
		return "__Host-ones_sign_in"
	}
	return "ones_sign_in"
}

func signInRejected() error {
	return errs.Unauthorized("invalid_sign_in_ticket", "restart organization sign-in")
}

func (h *Handler) startSignIn(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if site.Single || ctx.Request().URL.RawQuery != "" {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	attempt, err := h.service.StartSignIn(ctx, site.TenantID)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.browserCookieName(), attempt.BrowserToken, attempt.ExpiresAt)
	return redirect(ctx, h.hooks.AccountOrigin+accountEnterPath+"?"+url.Values{"state": {attempt.State}}.Encode())
}

var ticketForm = template.Must(template.New("ticket").Parse(
	`<!doctype html><html lang="zh"><meta charset="utf-8"><title>进入组织</title>
<form method="post" action="{{.Action}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="ticket" value="{{.Ticket}}">
<button type="submit">进入组织</button></form></html>`))

func (h *Handler) issueSignInTicket(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.SignInTicketInput](h, ctx)
	if !ok {
		return nil
	}
	input.BrowserToken = h.verifyBrowserToken(ctx.Request())
	ticket, org, err := h.service.IssueSignInTicket(ctx, raw, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if input.ChallengeID != "" || input.Code != "" {
		h.setMemberCookie(ctx, h.verifyCookieName(), "", time.Unix(1, 0))
	}
	origin, err := h.hooks.OrganizationOrigin(org.Slug)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if origin == h.hooks.AccountOrigin {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	headers := ctx.Response().Header()
	headers.Set("Referrer-Policy", "strict-origin")
	headers.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action "+origin)
	headers.Set("Content-Type", "text/html; charset=utf-8")
	return ticketForm.Execute(ctx.Response(), struct{ Action, State, Ticket string }{origin + completeEnterPath, input.State, ticket})
}

func (h *Handler) redeemSignInTicket(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	request := ctx.Request()
	origins := request.Header.Values("Origin")
	cookies := request.CookiesNamed(h.browserCookieName())
	media, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if site.Single || err != nil || media != "application/x-www-form-urlencoded" || request.URL.RawQuery != "" ||
		len(origins) != 1 || origins[0] != h.hooks.AccountOrigin || len(cookies) != 1 {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	body := h.hooks.LimitRequestBody(ctx, 4096)
	defer body.Close()
	encoded, err := io.ReadAll(body)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	form, err := url.ParseQuery(string(encoded))
	if err != nil || len(form) != 2 || len(form["state"]) != 1 || len(form["ticket"]) != 1 {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	member, err := h.service.RedeemSignInTicket(ctx, site.TenantID, form.Get("state"), form.Get("ticket"), cookies[0].Value, requestID)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.browserCookieName(), "", time.Unix(1, 0))
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), member.Token, member.ExpiresAt)
	h.hooks.ObserveMember(ctx, member.TenantID, member.MemberID)
	return redirect(ctx, "/")
}

func redirect(ctx kratoshttp.Context, target string) error {
	ctx.Response().Header().Set("Location", target)
	ctx.Response().WriteHeader(http.StatusSeeOther)
	return nil
}
