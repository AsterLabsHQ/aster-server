package api

import (
	"context"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identityapi "ones.local/backend/internal/api/identity"
)

type TenantLookup interface {
	TenantBySlug(context.Context, string) (string, error)
	SingleTenant(context.Context) (string, error)
	TenantSlug(context.Context, string) (string, error)
}

func (s service) requestSite(ctx context.Context, request *http.Request) (identityapi.Site, error) {
	host, ok := identityapi.RequestHost(request, s.trustedAuthProxyCIDRs)
	if !ok {
		return identityapi.Site{}, identityapi.ErrUnauthenticated
	}
	slug, account, ok := s.addresses.Match(host)
	if !ok {
		return identityapi.Site{}, identityapi.ErrUnauthenticated
	}
	site := identityapi.Site{Account: account, Single: s.addresses.Single(), Origin: s.addresses.AccountOrigin()}
	if !site.Single && account {
		return site, nil
	}
	if s.tenantLookup == nil {
		return identityapi.Site{}, errors.New("tenant address lookup is not configured")
	}
	var err error
	if site.Single {
		site.TenantID, err = s.tenantLookup.SingleTenant(ctx)
	} else {
		site.Origin, err = s.addresses.OrganizationOrigin(slug)
		if err != nil {
			return identityapi.Site{}, err
		}
		site.TenantID, err = s.tenantLookup.TenantBySlug(ctx, slug)
		if err == nil && site.TenantID == "" {
			err = identityapi.ErrUnauthenticated
		}
	}
	return site, err
}

func (s service) authorizeAccount(handler func(kratoshttp.Context, string, string) error) kratoshttp.HandlerFunc {
	return func(ctx kratoshttp.Context) error {
		requestID, err := ensureRequestID(ctx)
		if err != nil {
			return s.storeError(ctx, "", err)
		}
		ctx.Response().Header().Set("Cache-Control", "no-store")
		site, err := s.requestSite(ctx, ctx.Request())
		if err == nil && !site.Account {
			err = identityapi.ErrUnauthenticated
		}
		if err != nil {
			return s.storeError(ctx, requestID, err)
		}
		raw, err := identityapi.AccountSessionToken(ctx.Request(), s.secureCookies, !isReadMethod(ctx.Request().Method))
		if err != nil {
			return s.storeError(ctx, requestID, err)
		}
		return handler(ctx, requestID, raw)
	}
}
