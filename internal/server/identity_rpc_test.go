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
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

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
	onSlow  func()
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
		if a.onSlow != nil {
			a.onSlow()
		}
		<-ctx.Done()
		return authz.Subject{}, ctx.Err()
	}
	if token == "ones_pat_unavailable" {
		return authz.Subject{}, errors.New("identity repository unavailable")
	}
	if token == "ones_pat_deadline" {
		return authz.Subject{}, context.DeadlineExceeded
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
	updates  chan []*registry.ServiceInstance
	applied  chan struct{}
	received bool
	ctx      context.Context
}

func (d *rpcDirectory) Watch(ctx context.Context, name string) (registry.Watcher, error) {
	if name != "aster.identity" {
		return nil, errors.New("wrong identity service name")
	}
	d.ctx = ctx
	d.updates = make(chan []*registry.ServiceInstance)
	d.applied = make(chan struct{})
	return d, nil
}
func (d *rpcDirectory) Next() ([]*registry.ServiceInstance, error) {
	// The watch loop applies a snapshot before calling Next again.
	if d.received {
		select {
		case d.applied <- struct{}{}:
		case <-d.ctx.Done():
			return nil, d.ctx.Err()
		}
	}
	select {
	case items := <-d.updates:
		d.received = true
		return items, nil
	case <-d.ctx.Done():
		return nil, d.ctx.Err()
	}
}
func (*rpcDirectory) Stop() error { return nil }

func (d *rpcDirectory) publish(t *testing.T, items []*registry.ServiceInstance) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	select {
	case d.updates <- items:
	case <-timeout:
		t.Fatal("timed out publishing RPC snapshot")
	}
	select {
	case <-d.applied:
	case <-timeout:
		t.Fatal("timed out waiting for RPC snapshot")
	}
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
	client := pb.NewIdentityClient(conn)
	sub, err := client.Authenticate(t.Context(), &pb.AuthenticateRequest{
		Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"},
	})
	if err != nil || sub.GetMemberId() != "member" {
		t.Fatalf("identity RPC: %v, %v", sub, err)
	}
	_, err = client.Authenticate(t.Context(), &pb.AuthenticateRequest{
		Host: "localhost", Credential: &pb.AuthenticateRequest_Bearer{Bearer: "ones_pat_unavailable"},
	})
	st := status.Convert(err)
	details := st.Details()
	if st.Code() != codes.Unavailable || len(details) != 1 {
		t.Fatalf("expected marked Unavailable: %v, %v", st, details)
	}
	if info, ok := details[0].(*errdetails.ErrorInfo); !ok || info.Domain != "identity.aster" || info.Reason != "IDENTITY_UNAVAILABLE" {
		t.Fatalf("unexpected identity error details: %v", details)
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
	d := &rpcDirectory{}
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
	d.publish(t, live)
	check(nil)
	dbErr = errors.New("database unavailable")
	check(dbErr)
	dbErr = nil
	d.publish(t, nil)
	check(errIdentityUnavailable)
	d.publish(t, live)
	check(nil)
}

func TestIdentityRPCDisconnect(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.Discovery = rpcTestConfig(t)
	var endpoints []string
	for range 2 {
		a := &rpcAccounts{}
		srv, err := newIdentityRPC(cfg, Config{Identity: a, TenantLookup: a})
		if err != nil {
			t.Fatal(err)
		}
		ep, err := srv.Endpoint()
		if err != nil {
			t.Fatal(err)
		}
		// Force-close the listener and active transport while handling an RPC.
		a.onSlow = func() { go srv.Server.Stop() }
		done := make(chan error, 1)
		go func() { done <- srv.Start(t.Context()) }()
		defer func() { _ = srv.Stop(context.Background()); <-done }()
		endpoints = append(endpoints, ep.String())
	}
	d := &rpcDirectory{}
	c, stop, err := newRPCClient(cfg.Discovery, d)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	d.publish(t, []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: endpoints}})
	checkHealthy := func() {
		t.Helper()
		for range 2 {
			sub, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_test")
			if err != nil || sub.GetMemberId() != "member" {
				t.Fatalf("healthy replica: %v, %v", sub, err)
			}
		}
	}
	checkHealthy() // Warm both connections.
	if _, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_slow"); !errors.Is(err, errIdentityUnavailable) {
		t.Fatalf("disconnect: %v", err)
	}
	checkHealthy() // Both turns must now go to the remaining replica.
}

// Model gRPC observing the deadline before the context's cancellation callback.
type elapsedDeadline struct{ context.Context }

func (elapsedDeadline) Deadline() (time.Time, bool) { return time.Unix(0, 0), true }

func TestIdentityRPCTransportFailure(t *testing.T) {
	st := status.New(codes.Unavailable, "disconnected")
	if !identityTransportFailure(t.Context(), st) {
		t.Fatal("unmarked Unavailable did not count as a transport failure")
	}
	if identityTransportFailure(elapsedDeadline{t.Context()}, st) {
		t.Fatal("elapsed parent deadline counted as a transport failure")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if identityTransportFailure(ctx, st) {
		t.Fatal("caller cancellation counted as a transport failure")
	}
	marked, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "identity.aster", Reason: "OTHER_REASON"})
	if err != nil {
		t.Fatal(err)
	}
	if identityTransportFailure(t.Context(), marked) {
		t.Fatal("identity error counted as a transport failure")
	}
}

func checkBothReplicas(t *testing.T, c *identityClient, token string) {
	t.Helper()
	// Available alone would still be true if one replica were isolated.
	next := func() *grpc.ClientConn {
		t.Helper()
		conn, release, ok := c.rpc.Acquire()
		if !ok {
			t.Fatalf("%s: no replicas left", token)
		}
		release(false)
		return conn
	}
	if next() == next() {
		t.Fatalf("%s: isolated a healthy replica", token)
	}
}

func TestIdentityRPCUnavailableAtLocalDeadline(t *testing.T) {
	clientTLS, err := rpcTLS(rpcTestConfig(t), false)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		disconnect := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			<-ctx.Done()
			return status.Error(codes.Unavailable, "disconnected")
		}
		d := &rpcDirectory{}
		pool, stop, err := discovery.Watch(d, "aster.identity", "grpcs", func(u *url.URL) (*grpc.ClientConn, func(), error) {
			conn, err := grpc.NewClient("passthrough:///"+u.Host, grpc.WithTransportCredentials(credentials.NewTLS(clientTLS)),
				grpc.WithUnaryInterceptor(disconnect))
			return conn, func() { _ = conn.Close() }, err
		})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		c := &identityClient{rpc: pool}
		d.publish(t, []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://a:1234", "grpcs://b:1234"}}})
		if _, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_test"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("local deadline: %v", err)
		}
		checkBothReplicas(t, c, "local deadline")
	})
}

func TestIdentityRPC(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.Discovery = rpcTestConfig(t)
	caller, cancelCaller := context.WithCancel(t.Context())
	defer cancelCaller()
	a := &rpcAccounts{onSlow: cancelCaller}
	var endpoints []string
	for range 2 {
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
		endpoints = append(endpoints, ep.String())
	}
	d := &rpcDirectory{}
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
			entries = []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: endpoints}}
		}
		d.publish(t, entries)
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
	checkFailure := func(ctx context.Context, token string, want error) {
		t.Helper()
		if _, err := auth(ctx, "localhost", token); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", token, err, want)
		}
		checkBothReplicas(t, c, token)
	}
	checkFailure(t.Context(), "ones_pat_unavailable", errIdentityUnavailable)
	checkFailure(t.Context(), "ones_pat_deadline", context.DeadlineExceeded)
	checkFailure(caller, "ones_pat_slow", context.Canceled)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	checkFailure(ctx, "ones_pat_slow", context.DeadlineExceeded)
	checkFailure(caller, "ones_pat_test", context.Canceled)
	start := time.Now()
	checkFailure(t.Context(), "ones_pat_slow", context.DeadlineExceeded)
	if elapsed := time.Since(start); elapsed < 3*time.Second {
		t.Fatalf("slow RPC returned before the client timeout: %s", elapsed)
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
	conn, err := grpc.NewClient("passthrough:///"+strings.TrimPrefix(endpoints[0], "grpcs://"), grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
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
	d.publish(t, []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://" + plain.Listener.Addr().String()}}})
	if _, err := auth(t.Context(), "localhost", "ones_pat_test"); !errors.Is(err, errIdentityUnavailable) || !c.rpc.Available() {
		t.Fatalf("expected failed request with last replica retained: %v", err)
	}
}

func TestIdentityRPCSingleReplicaRecovery(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.Discovery = rpcTestConfig(t)
	d := &rpcDirectory{}
	c, stop, err := newRPCClient(cfg.Discovery, d)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	// Drop the first handshake, keeping the same listener for recovery.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() {
		if conn, err := lis.Accept(); err == nil {
			_ = conn.Close()
		}
	}()
	d.publish(t, []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://" + lis.Addr().String()}}})
	if _, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_test"); !errors.Is(err, errIdentityUnavailable) {
		t.Fatalf("expected failed handshake: %v", err)
	}
	conn, release, ok := c.rpc.Acquire()
	if !ok {
		t.Fatal("last replica not immediately selectable")
	}
	defer release(false)
	a := &rpcAccounts{}
	srv, err := newIdentityRPC(cfg, Config{Identity: a, TenantLookup: a})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	defer func() { srv.Server.Stop(); <-done }()
	// Selection is immediate, but gRPC backs off before reconnecting.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		if !conn.WaitForStateChange(ctx, state) {
			t.Fatalf("gRPC did not reconnect: %v", state)
		}
	}
	sub, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_test")
	if err != nil || sub.GetMemberId() != "member" {
		t.Fatalf("same address without a snapshot refresh: %v, %v", sub, err)
	}
}
