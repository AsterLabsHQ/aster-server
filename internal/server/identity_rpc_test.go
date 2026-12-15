package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

type rpcAccounts struct {
	identitybiz.Repo
	identitybiz.TenantLookup
	revoked atomic.Bool
}

func (*rpcAccounts) SingleTenant(context.Context) (string, error)         { return "tenant", nil }
func (*rpcAccounts) TenantBySlug(context.Context, string) (string, error) { return "tenant", nil }
func (*rpcAccounts) Me(context.Context, authz.Subject) (identitybiz.Member, error) {
	return identitybiz.Member{ID: "member"}, nil
}
func (*rpcAccounts) ResolveMemberSession(context.Context, string, string) (identitybiz.MemberSession, error) {
	return identitybiz.MemberSession{TenantID: "tenant", MemberID: "member"}, nil
}
func (a *rpcAccounts) ResolveMemberAccessToken(ctx context.Context, tenant, token string) (authz.Subject, error) {
	if a.revoked.Load() {
		return authz.Subject{}, identityapi.ErrUnauthenticated
	}
	if token == "ones_pat_slow" {
		<-ctx.Done()
		return authz.Subject{}, ctx.Err()
	}
	if token == "ones_pat_unavailable" {
		return authz.Subject{}, errors.New("identity repository unavailable")
	}
	return authz.NewMemberSubject(tenant, "member")
}

type rpcApps struct{ openbiz.Repo }

func (rpcApps) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	sub, _ := authz.NewInstallationSubject("tenant", "app", "install")
	return authz.NewInstallationBearer(sub, sha256.Sum256([]byte(token)))
}
func (rpcApps) ApplicationIdentity(context.Context, authz.InstallationBearer) (openbiz.ApplicationIdentity, error) {
	return openbiz.ApplicationIdentity{ApplicationID: "app", InstallationID: "install", TenantID: "tenant"}, nil
}

type rpcDirectory struct {
	registry.Discovery
	updates chan []*registry.ServiceInstance
	ctx     context.Context
}

func (d *rpcDirectory) Watch(ctx context.Context, name string) (registry.Watcher, error) {
	if name != "aster.identity" {
		return nil, errors.New("wrong identity service name")
	}
	d.ctx = ctx
	return d, nil
}
func (d *rpcDirectory) Next() ([]*registry.ServiceInstance, error) {
	select {
	case items := <-d.updates:
		return items, nil
	case <-d.ctx.Done():
		return nil, d.ctx.Err()
	}
}
func (*rpcDirectory) Stop() error { return nil }

func (d *rpcDirectory) publish(items []*registry.ServiceInstance) {
	// The watch loop applies a snapshot before calling Next again.
	// A second unbuffered send confirms the first update was applied.
	d.updates <- items
	d.updates <- items
}

func rpcTestConfig(t *testing.T) conf.DiscoveryConfig {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"aster.identity"}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(kind string, b []byte) string {
		path := filepath.Join(dir, kind)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cert := write("CERTIFICATE", der)
	return conf.DiscoveryConfig{Mode: conf.DiscoveryDynamic, GRPCAddr: "127.0.0.1:0", Cert: cert, CA: cert, Key: write("PRIVATE KEY", key)}
}

func TestIdentityRPCWithoutRegistrar(t *testing.T) {
	logtest.PreserveDefault(t)
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Discovery = rpcTestConfig(t)
	cfg.Discovery.Mode = conf.DiscoveryK8s
	accounts := &rpcAccounts{}
	deps := Config{Identity: accounts, TenantLookup: accounts}
	logger := slog.New(slog.DiscardHandler)
	var d discovery.Discovery
	backend, stop, err := NewBackendHTTPServer(cfg, deps, logger, d)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	state := lifecycle.New(0)
	defer state.Cancel()
	app, cleanup, err := NewBackendApp(t.Context(), cfg, backend, deps, logger, d, state)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	select {
	case err := <-done:
		t.Fatalf("identity exited before startup: %v", err)
	case <-state.Started():
	}
	defer func() {
		if err := errors.Join(app.Stop(), <-done, state.Join(t.Context())); err != nil || state.DrainFailed() {
			t.Errorf("identity shutdown: %v", err)
		}
	}()
	var addr string
	for _, ep := range app.Endpoint() {
		if host, ok := strings.CutPrefix(ep, "grpcs://"); ok {
			addr = host
		}
	}
	if addr == "" || state.DeregisterTimeout() != 0 {
		t.Fatalf("unexpected endpoints or registrar: %v", app.Endpoint())
	}
	clientTLS, err := rpcTLS(cfg.Discovery, false)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(credentials.NewTLS(clientTLS)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sub, err := pb.NewIdentityClient(conn).Authenticate(t.Context(), &pb.AuthenticateRequest{
		Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"},
	})
	if err != nil || sub.GetMemberId() != "member" {
		t.Fatalf("identity RPC: %v, %v", sub, err)
	}
}

func TestBackendReadyTracksIdentityPool(t *testing.T) {
	for _, mode := range []conf.DiscoveryMode{conf.DiscoveryDynamic, conf.DiscoveryK8s} {
		t.Run(string(mode), func(t *testing.T) {
			checkIdentityPool(t, mode)
		})
	}
}

func checkIdentityPool(t *testing.T, mode conf.DiscoveryMode) {
	cfg := httpRoleConfig(t, conf.RoleProject)
	cfg.Discovery = rpcTestConfig(t)
	cfg.Discovery.Mode = mode
	cfg.Upstreams = nil
	d := &rpcDirectory{updates: make(chan []*registry.ServiceInstance)}
	var dbErr error
	deps := Config{HealthCheck: func(context.Context) error { return dbErr }}
	srv, cleanup, err := NewBackendHTTPServer(cfg, deps, slog.New(slog.DiscardHandler), discovery.Discovery{GRPC: d})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	check := func(want error) {
		t.Helper()
		if err := srv.ready(t.Context()); !errors.Is(err, want) {
			t.Fatalf("ready = %v, want %v", err, want)
		}
	}
	live := []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://127.0.0.1:1234"}}}
	check(errIdentityUnavailable)
	d.publish(live)
	check(nil)
	dbErr = errors.New("database unavailable")
	check(dbErr)
	dbErr = nil
	d.publish(nil)
	check(errIdentityUnavailable)
	d.publish(live)
	check(nil)
}

func TestIdentityRPC(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.Discovery = rpcTestConfig(t)
	a := &rpcAccounts{}
	srv, err := newIdentityRPC(cfg, Config{Identity: a, OpenPlatform: rpcApps{}, TenantLookup: a})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := srv.Endpoint()
	if err != nil || ep.Scheme != "grpcs" {
		t.Fatalf("invalid RPC endpoint: %v %v", ep, err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Start(t.Context()) }()
	defer func() { _ = srv.Stop(context.Background()); <-done }()
	d := &rpcDirectory{updates: make(chan []*registry.ServiceInstance)}
	c, stop, err := newRPCClient(cfg.Discovery, d)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	auth := func(ctx context.Context, host, bearer string) (authenticatedHTTPRequest, error) {
		req := httptest.NewRequest("GET", "https://"+host+"/", nil)
		req.Header.Set("Cookie", "__Host-ones_session=ones_member_fixture")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		return c.authenticate(ctx, req, "tenant", true)
	}
	update := func(available bool) {
		t.Helper()
		var entries []*registry.ServiceInstance
		if available {
			entries = []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{ep.String()}}}
		}
		d.publish(entries)
	}
	update(true)
	for _, token := range []string{"ones_pat_test", "ones_app_test", ""} {
		got, err := auth(t.Context(), "localhost", token)
		if err != nil {
			t.Fatalf("credential rejected: %v", err)
		}
		if token == "ones_app_test" {
			if got.subject.InstallationID() != "install" || got.bearer.TokenDigest() != sha256.Sum256([]byte(token)) {
				t.Fatal("wrong installation proof")
			}
		} else if got.subject.MemberID() != "member" || (got.sessionToken != "") != (token == "") {
			t.Fatal("wrong member credential")
		}
	}
	if _, err := auth(t.Context(), "wrong.test", "ones_pat_test"); !errors.Is(err, identityapi.ErrUnauthenticated) {
		t.Fatalf("foreign host: %v", err)
	}
	if _, err := auth(t.Context(), "localhost", "ones_pat_unavailable"); !errors.Is(err, errIdentityUnavailable) || !c.rpc.Available() {
		t.Fatalf("application failure retired a healthy connection: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := auth(ctx, "localhost", "ones_pat_slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	ctx, cancel2 := context.WithCancel(t.Context())
	cancel2()
	if _, err := auth(ctx, "localhost", "ones_pat_test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	update(false)
	if _, err := auth(t.Context(), "localhost", "ones_pat_test"); !errors.Is(err, errIdentityUnavailable) {
		t.Fatal("retired connection used")
	}
	update(true)
	a.revoked.Store(true)
	if _, err := auth(t.Context(), "localhost", "ones_pat_test"); !errors.Is(err, identityapi.ErrUnauthenticated) {
		t.Fatal("revoked token accepted or identity unreachable")
	}
	tlsConfig, err := rpcTLS(cfg.Discovery, false)
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig.Certificates = nil
	conn, err := grpc.NewClient("passthrough:///"+ep.Host, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := pb.NewIdentityClient(conn).Authenticate(t.Context(), &pb.AuthenticateRequest{Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"}}); err == nil {
		t.Fatal("accepted missing client certificate")
	}
	// A plain HTTP listener cannot complete the RPC handshake.
	plain := httptest.NewServer(nil)
	defer plain.Close()
	d.publish([]*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://" + plain.Listener.Addr().String()}}})
	if _, err := auth(t.Context(), "localhost", "ones_pat_test"); err == nil || c.rpc.Available() {
		t.Fatalf("broken transport stayed in rotation: %v", err)
	}
}
