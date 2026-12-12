package config

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func TestLoadTrustedAuthProxyCIDRs(t *testing.T) {
	env := map[string]string{"ONES_DATABASE_URL": "postgres://ones:fixture@127.0.0.1:5432/ones_test?sslmode=disable"}
	cfg, err := Load(RoleServe, envFromMap(env))
	if err != nil || len(cfg.HTTP.TrustedAuthProxyCIDRs) != 0 {
		t.Fatalf("default trusted auth proxies = %v, err = %v", cfg.HTTP.TrustedAuthProxyCIDRs, err)
	}

	env["ONES_AUTH_TRUSTED_PROXY_CIDRS"] = " 192.0.2.33/24 , 2001:db8::1/128 "
	cfg, err = Load(RoleServe, envFromMap(env))
	want := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::1/128")}
	if err != nil || !slices.Equal(cfg.HTTP.TrustedAuthProxyCIDRs, want) {
		t.Fatalf("trusted auth proxies = %v, want %v, err = %v", cfg.HTTP.TrustedAuthProxyCIDRs, want, err)
	}
	for _, invalid := range []string{"example.test", "192.0.2.0/24,", "::ffff:192.0.2.0/120"} {
		env["ONES_AUTH_TRUSTED_PROXY_CIDRS"] = invalid
		_, err := Load(RoleServe, envFromMap(env))
		var invalidConfig *ValidationError
		if !errors.As(err, &invalidConfig) || len(invalidConfig.Issues) != 1 || invalidConfig.Issues[0].EnvVar != "ONES_AUTH_TRUSTED_PROXY_CIDRS" {
			t.Errorf("invalid trusted auth proxy list %q returned %v", invalid, err)
		}
	}
}
