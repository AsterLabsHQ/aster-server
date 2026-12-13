package server

import (
	"context"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

type fixtureTenants struct {
	single string
	orgs   map[string]string
}

func (f fixtureTenants) TenantBySlug(_ context.Context, slug string) (string, error) {
	return f.orgs[slug], nil
}

func (f fixtureTenants) SingleTenant(context.Context) (string, error) { return f.single, nil }

func (f fixtureTenants) TenantSlug(_ context.Context, id string) (string, error) {
	for slug, tenant := range f.orgs {
		if tenant == id {
			return slug, nil
		}
	}
	return f.single, nil
}

func registerFixture(server *kratoshttp.Server, cfg Config) error {
	var err error
	if cfg.TenantAddresses.AccountOrigin() == "" {
		cfg.TenantAddresses, err = conf.NewTenantAddresses("single", "example.com", cfg.PlainHTTP)
		if err != nil {
			return err
		}
	}
	if cfg.TenantLookup == nil {
		cfg.TenantLookup = fixtureTenants{single: "tenant"}
	}
	if cfg.MemberTokenIsHuman == nil {
		cfg.MemberTokenIsHuman = func(context.Context, authz.Subject) (bool, error) { return true, nil }
	}
	return Register(server, cfg)
}
