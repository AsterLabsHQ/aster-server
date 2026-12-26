package server_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	planningproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

// Exercise both paths through planning. Member reads re-authenticate over HTTP.
// Account writes must retain their in-transaction platform administrator check.
func TestSplitCalendarAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	accounts := newIdentityTestService(db)
	member, err := authz.NewMemberSubject(schema.DemoTenantID, schema.DemoMemberID)
	must(t, err)
	pat, err := accounts.IssueMemberAccessToken(ctx, member, member.MemberID(), identitybiz.IssueMemberAccessTokenInput{Name: "split"})
	must(t, err)
	admin, err := accounts.CreatePlatformAdmin(ctx, "calendar@example.test", "Calendar owner")
	must(t, err)
	session, err := accounts.CompleteAccountPasswordSetup(ctx, admin.Setup.Token, "calendar fixture password")
	must(t, err)

	logger := slog.New(slog.DiscardHandler)
	cfg, err := conf.Load(conf.RolePlanning, func(key string) string {
		if key == "ONES_DATABASE_URL" {
			return "postgres://localhost/unused"
		}
		return ""
	})
	must(t, err)
	backend := func(role conf.Role, ports api.Config) http.Handler {
		t.Helper()
		ports.TenantLookup = accounts
		ports.MemberTokenIsHuman = data.NewMemberTokenHumanCheck(db)
		local := cfg
		local.Role = role
		srv, cleanup, err := api.NewBackendHTTPServer(local, ports, logger, discovery.Discovery{}, nil)
		must(t, err)
		t.Cleanup(cleanup)
		listener := httptest.NewServer(srv)
		t.Cleanup(listener.Close)
		cfg.Upstreams[role], err = url.Parse(listener.URL)
		must(t, err)
		return srv
	}
	backend(conf.RoleIdentity, api.Config{Identity: accounts})
	plans := scheduling.NewPlanningRepo(platformdb.NewTxManager(db), datafixture.NewCrossSpaceService(db).Hooks(), newWorkItemTestService(db), planningproviders.CalendarAuthorization(accounts))
	planning := backend(conf.RolePlanning, api.Config{Planning: planningbiz.NewUsecase(plans)})
	const path = "https://localhost/open/v1/holiday-calendars"
	check := func(req *http.Request, status int) {
		t.Helper()
		rec := httptest.NewRecorder()
		planning.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", req.Method, req.URL.Path, rec.Code, status, rec.Body)
		}
	}
	read := func(status int) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+pat.Token)
		check(req, status)
	}
	read(200)
	must(t, accounts.RevokeMemberAccessToken(ctx, member, member.MemberID(), pat.ID))
	read(401)

	for _, csrf := range []bool{false, true} {
		req := httptest.NewRequest("PUT", path+"/ZZ/2028", strings.NewReader(`{"days":[{"date":"2028-01-01","working":false,"name":"Holiday"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: identityapi.AccountSessionCookieName(true), Value: session.Token})
		if csrf {
			req.Header.Set("X-CSRF-Token", identityapi.AccountSessionCSRF(session.Token))
			check(req, 200)
		} else {
			check(req, 403)
		}
	}
}
