package identity

import (
	"crypto/rand"
	"encoding/base64"
	"html/template"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
)

func (h *Handler) accountPage(ctx kratoshttp.Context) error {
	return h.renderAccountPage(ctx, "", "")
}

func (h *Handler) accountEnter(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	states := ctx.Request().URL.Query()["state"]
	if site.Single || len(states) != 1 || h.service == nil {
		return h.hooks.ReportError(ctx, requestID, signInRejected())
	}
	org, err := h.service.SignInOrganization(ctx, states[0])
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.renderAccountPage(ctx, states[0], org.Name)
}

func (h *Handler) renderAccountPage(ctx kratoshttp.Context, state, organization string) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if _, err = h.accountSite(ctx); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	var nonce [18]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	value := base64.RawStdEncoding.EncodeToString(nonce[:])
	headers := ctx.Response().Header()
	headers.Set("Content-Type", "text/html; charset=utf-8")
	headers.Set("Referrer-Policy", "strict-origin")
	headers.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; connect-src 'self'; script-src 'nonce-"+value+"'; form-action 'self' https:")
	return accountPageTemplate.Execute(ctx.Response(), struct{ Nonce, State, Organization string }{value, state, organization})
}

var accountPageTemplate = template.Must(template.New("account").Parse(`<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>账号中心</title></head>
<body data-state="{{.State}}">
<main>
<h1>账号中心</h1>
{{if .Organization}}<p>进入 {{.Organization}}</p>{{end}}
<p id="message" role="alert"></p>
<form id="login" method="post" hidden>
<label>邮箱或手机号 <input name="login" autocomplete="username" required></label>
<label>密码 <input name="password" type="password" autocomplete="current-password" required></label>
<button>登录</button>
</form>
<form id="setup" method="post" hidden>
<label>新密码 <input name="password" type="password" autocomplete="new-password" minlength="10" required></label>
<button>设置密码</button>
</form>
<button id="continue" hidden>进入组织</button>
<ul id="organizations"></ul>
<button id="logout" hidden>退出账号中心</button>
</main>
<script nonce="{{.Nonce}}">
const api = '/open/v1/account';
const byID = id => document.getElementById(id);
const message = byID('message');
const state = document.body.dataset.state;
const fragment = new URLSearchParams(location.hash.slice(1));
const setupToken = fragment.get('password-setup');
if (setupToken !== null) history.replaceState(null, '', location.pathname + location.search);
const json = (method, body, csrf) => ({
  method,
  headers: {'Content-Type': 'application/json', ...(csrf ? {'X-CSRF-Token': csrf} : {})},
  body: body === undefined ? undefined : JSON.stringify(body)
});
let csrf;
function action(id, callback) {
  const element = byID(id);
  element.addEventListener(element.tagName === 'FORM' ? 'submit' : 'click', async event => {
    event.preventDefault();
    message.textContent = '';
    try { await callback(); } catch { message.textContent = '操作失败，请重新确认身份或链接。'; }
  });
}
async function requireOK(response) {
  if (!response.ok) throw new Error('request failed');
  return response;
}
async function display() {
  const response = await fetch(api + '/session');
  if (!response.ok) {
    byID('login').hidden = false;
    return;
  }
  csrf = (await response.json()).csrfToken;
  byID('login').hidden = true;
  byID('logout').hidden = false;
  if (state) {
    byID('continue').hidden = false;
    return;
  }
  const organizations = await requireOK(await fetch(api + '/organizations'));
  for (const organization of (await organizations.json()).items) {
    const item = document.createElement('li');
    const link = document.createElement('a');
    link.href = organization.url;
    link.textContent = organization.name;
    item.appendChild(link);
    byID('organizations').appendChild(item);
  }
}
action('login', async () => {
  const fields = new FormData(byID('login'));
  await requireOK(await fetch(api + '/session', json('POST', Object.fromEntries(fields))));
  byID('login').reset();
  await display();
});
action('setup', async () => {
  const password = new FormData(byID('setup')).get('password');
  await requireOK(await fetch(api + '/password-setup:complete', json('POST', {token:setupToken,password})));
  byID('setup').reset();
  byID('setup').hidden = true;
  await display();
});
action('continue', async () => {
  const response = await requireOK(await fetch(api + '/enter:issue', json('POST', {state}, csrf)));
  const form = new DOMParser().parseFromString(await response.text(),'text/html').querySelector('form');
  const submit = document.importNode(form, true);
  document.body.appendChild(submit);
  submit.submit();
});
action('logout', async () => {
  await requireOK(await fetch(api + '/session', json('DELETE', undefined, csrf)));
  location.reload();
});
if (setupToken !== null) {
  fetch(api + '/password-setup:inspect', json('POST', {token:setupToken})).then(requireOK)
    .then(() => {byID('setup').hidden=false;}).catch(() => {message.textContent='链接无效或已过期。';});
} else {
  display().catch(() => {message.textContent='无法读取登录状态。';});
}
</script>
</body></html>`))
