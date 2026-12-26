package conf

import (
	"net/url"
	"testing"
)

func TestCanonicalOrganizationAndSetupLinks(t *testing.T) {
	for _, test := range []struct {
		mode, domain, account, organization string
		plain                               bool
	}{
		{"single", "localhost:8443", "http://localhost:8443", "http://localhost:8443", true},
		{"subdomain", "ones.example.test", "https://account.ones.example.test", "https://studio.ones.example.test", false},
	} {
		addresses, err := NewTenantAddresses(test.mode, test.domain, test.plain)
		if err != nil {
			t.Fatal(err)
		}
		organization, err := addresses.OrganizationOrigin("studio")
		if err != nil || organization != test.organization || addresses.AccountOrigin() != test.account {
			t.Fatalf("%s organization=%q account=%q err=%v", test.mode, organization, addresses.AccountOrigin(), err)
		}
		for _, setup := range []struct {
			origin, path string
			personal     bool
		}{
			{organization, "/", false}, {addresses.AccountOrigin(), "/open/v1/account", true},
		} {
			raw := PasswordSetupURL(setup.origin, setup.personal, "fixture+token/secret")
			link, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			params, err := url.ParseQuery(link.EscapedFragment())
			if err != nil || link.RawQuery != "" || link.Path != setup.path || link.Scheme+"://"+link.Host != setup.origin ||
				params.Get("password-setup") != "fixture+token/secret" {
				t.Fatalf("%s generated incorrect setup link %q", test.mode, raw)
			}
		}
		inviteRaw := InvitationURL(addresses.AccountOrigin(), "ones_invite_fixture+token/secret")
		inviteLink, err := url.Parse(inviteRaw)
		if err != nil {
			t.Fatal(err)
		}
		inviteParams, err := url.ParseQuery(inviteLink.EscapedFragment())
		if err != nil || inviteLink.RawQuery != "" || inviteLink.Path != "/invitations" ||
			inviteLink.Scheme+"://"+inviteLink.Host != addresses.AccountOrigin() ||
			inviteParams.Get("token") != "ones_invite_fixture+token/secret" {
			t.Fatalf("%s generated incorrect invitation link %q", test.mode, inviteRaw)
		}
	}
}

func TestReservedTenantSlugs(t *testing.T) {
	for _, slug := range []string{"account", "api", "www", "admin"} {
		if ValidTenantSlug(slug) {
			t.Fatalf("reserved slug %q was accepted", slug)
		}
	}
	addresses, err := NewTenantAddresses(SubdomainAddressMode, "ones.example.test", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{
		"acme-studio",
		"static", "assets", "cdn", "mail", "smtp", "app",
		"login", "sso", "auth", "status", "help", "docs",
		"support", "platform", "system", "root",
	} {
		host := slug + ".ones.example.test"
		if got, account, ok := addresses.Match(host); !ok || account || got != slug {
			t.Fatalf("existing tenant host %q did not resolve", host)
		}
		if origin, err := addresses.OrganizationOrigin(slug); err != nil || origin != "https://"+host {
			t.Fatalf("existing tenant %q origin=%q err=%v", slug, origin, err)
		}
	}
}
