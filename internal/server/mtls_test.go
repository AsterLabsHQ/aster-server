package server

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/tlsidentity"
)

func rpcTestConfig(t *testing.T) conf.DiscoveryConfig {
	t.Helper()
	cfg := newTestCA(t, 1).workload(t, "identity")
	cfg.Mode = conf.DiscoveryDynamic
	return cfg
}

// testCA issues workload certificates whose serial names the CA generation.
type testCA struct {
	serial int64
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	pem    []byte
}

func newTestCA(t *testing.T, serial int64) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(100 + serial), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{serial, ca, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca testCA) workload(t *testing.T, account string) conf.DiscoveryConfig {
	t.Helper()
	dir := t.TempDir()
	cfg := conf.DiscoveryConfig{
		Mode: conf.DiscoveryK8s, GRPCAddr: "127.0.0.1:0",
		CA: filepath.Join(dir, "ca"), Cert: filepath.Join(dir, "cert"), Key: filepath.Join(dir, "key"),
	}
	writeTestFile(t, cfg.CA, ca.pem)
	ca.issue(t, cfg, "/ns/aster/sa/"+account)
	return cfg
}

// issue replaces the leaf and key but leaves the trust bundle alone.
func (ca testCA) issue(t *testing.T, cfg conf.DiscoveryConfig, paths ...string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(ca.serial), NotBefore: ca.cert.NotBefore, NotAfter: time.Now().Add(time.Hour),
		DNSNames:    []string{"aster.identity", "identity.test.svc"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	for _, path := range paths {
		leaf.URIs = append(leaf.URIs, &url.URL{Scheme: "spiffe", Host: "aster.test", Path: path})
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cfg.Cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if der, err = x509.MarshalPKCS8PrivateKey(key); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cfg.Key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func rpcTestClient(t *testing.T, d conf.DiscoveryConfig) *tlsidentity.Loader {
	t.Helper()
	return rpcTestIdentity(t, conf.Config{Role: conf.RoleProject, Discovery: d})
}

func rpcTestIdentity(t *testing.T, cfg conf.Config) *tlsidentity.Loader {
	t.Helper()
	id, stop, err := NewBackendIdentity(cfg, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return id
}

func TestBackendIdentityStartup(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	id, stop, err := NewBackendIdentity(cfg, nil, nil)
	if err != nil || id != nil {
		t.Fatalf("static identity = %v, %v", id, err)
	}
	stop()
	for _, mode := range []conf.DiscoveryMode{conf.DiscoveryDynamic, conf.DiscoveryK8s} {
		cfg.Discovery.Mode = mode
		if _, _, err := NewBackendIdentity(cfg, nil, nil); err == nil {
			t.Errorf("%s accepted missing TLS material", mode)
		}
	}
}

func TestIdentityKeepalive(t *testing.T) {
	p := identityKeepalive()
	if p.MaxConnectionAge != 20*time.Minute || p.MaxConnectionAgeGrace != 30*time.Second {
		t.Fatalf("identity keepalive = %+v", p)
	}
}

func startMTLSServer(t *testing.T, srv lifecycle.RegisteredServer, scheme string) string {
	t.Helper()
	ep, err := srv.Endpoint()
	if err != nil || ep.Scheme != scheme {
		t.Fatalf("expected %s endpoint, got %v, %v", scheme, ep, err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Start(t.Context()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Stop(ctx); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return ep.Host
}

// mtlsBackend is an identity process in k8s mode with real listeners.
type mtlsBackend struct {
	*BackendHTTPServer
	files     conf.DiscoveryConfig
	http, rpc string
	offset    atomic.Int64 // moves only this process's clock
}

func startMTLSBackend(t *testing.T, ca testCA, provider *telemetry.Provider, logger *slog.Logger) *mtlsBackend {
	t.Helper()
	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Discovery = ca.workload(t, "identity")
	b := &mtlsBackend{files: cfg.Discovery}
	id, stop, err := tlsidentity.New(tlsidentity.Config{
		CA: b.files.CA, Cert: b.files.Cert, Key: b.files.Key, Server: true, Client: true, Account: "identity",
		Now: func() time.Time { return time.Now().Add(time.Duration(b.offset.Load())) },
	}, logger, provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	accounts := &rpcAccounts{}
	deps := Config{Identity: accounts, TenantLookup: accounts, HealthCheck: func(context.Context) error { return nil }}
	srv, cleanup, err := NewBackendHTTPServer(cfg, deps, logger, discovery.Discovery{}, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	rpc, err := newIdentityRPC(cfg, deps, id, logger)
	if err != nil {
		t.Fatal(err)
	}
	b.BackendHTTPServer = srv
	b.http, b.rpc = startMTLSServer(t, srv, "https"), startMTLSServer(t, rpc, "grpcs")
	return b
}

// dialRPC reuses one credentials object, just as a reconnecting channel does.
func (b *mtlsBackend) dialRPC(t *testing.T, id *tlsidentity.Loader) *grpc.ClientConn {
	t.Helper()
	c, err := grpc.NewClient("passthrough:///"+b.rpc, grpc.WithTransportCredentials(newRPCCredentials(id)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (b *mtlsBackend) dialHTTPS(t *testing.T, id *tlsidentity.Loader) (*tls.Conn, error) {
	t.Helper()
	cfg, _, err := id.ClientConfig("aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", b.http, cfg)
	if err == nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	return conn, err
}

func authenticateRPC(ctx context.Context, c *grpc.ClientConn, opts ...grpc.CallOption) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := pb.NewIdentityClient(c).Authenticate(ctx, &pb.AuthenticateRequest{
		Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"},
	}, opts...)
	return err
}

func getHTTPS(conn *tls.Conn, method, path string) (int, string, error) {
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, "", err
	}
	if _, err := io.WriteString(conn, method+" "+path+" HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n"); err != nil {
		return 0, "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestBackendMTLSRotationAndExpiry(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider, err := telemetry.Init(t.Context(), telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	oldCA, newCA := newTestCA(t, 1), newTestCA(t, 2)
	backend := startMTLSBackend(t, oldCA, provider, slog.New(slog.DiscardHandler))
	if err := backend.ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Each caller has its own files and a real clock, so only the backend can
	// be the side that rejects an expired identity below.
	api, gateway := oldCA.workload(t, "project"), oldCA.workload(t, "business-gateway")
	apiID := rpcTestIdentity(t, conf.Config{Role: conf.RoleProject, Discovery: api})
	gatewayID := rpcTestIdentity(t, conf.Config{Role: conf.RoleBusinessGateway, Discovery: gateway})
	reload := func() {
		t.Helper()
		for _, id := range []*tlsidentity.Loader{backend.identity, apiID, gatewayID} {
			if err := id.Reload(); err != nil {
				t.Fatal(err)
			}
		}
	}
	bundle := func(data []byte) {
		t.Helper()
		for _, cfg := range []conf.DiscoveryConfig{backend.files, api, gateway} {
			writeTestFile(t, cfg.CA, data)
		}
		reload()
	}
	dial := func() (*grpc.ClientConn, *tls.Conn) {
		t.Helper()
		h, err := backend.dialHTTPS(t, gatewayID)
		if err != nil {
			t.Fatal(err)
		}
		return backend.dialRPC(t, apiID), h
	}
	check := func(c *grpc.ClientConn, h *tls.Conn, serial int64) {
		t.Helper()
		var p peer.Peer
		if err := authenticateRPC(t.Context(), c, grpc.Peer(&p)); err != nil {
			t.Fatal(err)
		}
		if got := p.AuthInfo.(credentials.TLSInfo).State.PeerCertificates[0].SerialNumber.Int64(); got != serial {
			t.Fatalf("gRPC serial = %d, want %d", got, serial)
		}
		if code, body, err := getHTTPS(h, "GET", "/healthz"); err != nil || code != http.StatusOK {
			t.Fatalf("HTTPS health = %d %s, %v", code, body, err)
		}
		if got := h.ConnectionState().PeerCertificates[0].SerialNumber.Int64(); got != serial {
			t.Fatalf("HTTPS serial = %d, want %d", got, serial)
		}
	}
	root := func(ca testCA) string {
		block, _ := pem.Decode(ca.pem)
		hash := sha256.Sum256(block.Bytes)
		return hex.EncodeToString(hash[:])
	}
	oldRoot, newRoot := root(oldCA), root(newCA)

	anonymous, _, err := gatewayID.ClientConfig("aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	anonymous.Certificates = nil
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: anonymous}, Timeout: 5 * time.Second}
	if resp, err := client.Get("https://" + backend.http + "/healthz"); err == nil {
		resp.Body.Close()
		t.Fatal("HTTPS accepted a client without a certificate")
	}
	c1, h1 := dial()
	check(c1, h1, 1)
	checkTLSRoots(t, reader, oldRoot)

	// Distribute both anchors before rotating either end of the channel.
	bundle(slices.Concat(oldCA.pem, newCA.pem))
	checkTLSRoots(t, reader, oldRoot, newRoot)
	if _, got, err := backend.identity.ClientConfig("aster.identity"); err != nil || got != oldRoot {
		t.Fatalf("bundle update changed leaf root: %v, %v", got, err)
	}
	newCA.issue(t, backend.files, "/ns/aster/sa/identity")
	newCA.issue(t, api, "/ns/aster/sa/project")
	newCA.issue(t, gateway, "/ns/aster/sa/business-gateway")
	reload()
	c2, h2 := dial()
	check(c2, h2, 2)
	check(c1, h1, 1)
	checkMTLSConnections(t, reader, oldRoot, 1)
	checkMTLSConnections(t, reader, newRoot, 1)
	if err := c1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h1.Close(); err != nil {
		t.Fatal(err)
	}
	checkMTLSConnections(t, reader, oldRoot, 0)

	bundle(newCA.pem)
	checkTLSRoots(t, reader, newRoot)
	check(c2, h2, 2)
	checkMTLSConnections(t, reader, newRoot, 1)
	// A workload still on the old chain trusts the backend, but not vice versa.
	stale := oldCA.workload(t, "business-gateway")
	writeTestFile(t, stale.CA, slices.Concat(oldCA.pem, newCA.pem))
	staleID := rpcTestIdentity(t, conf.Config{Role: conf.RoleBusinessGateway, Discovery: stale})
	if conn, err := backend.dialHTTPS(t, staleID); err == nil {
		// A TLS 1.3 client learns about a rejected certificate on first read.
		if code, _, err := getHTTPS(conn, "GET", "/healthz"); err == nil {
			t.Fatalf("a removed root still authenticated: %d", code)
		}
	}
	c3, h3 := dial()
	check(c3, h3, 2)

	backend.offset.Store(int64(90 * time.Minute))
	// The request path must not depend on the expiry timer having fired.
	if code, _, err := getHTTPS(h3, "GET", "/healthz"); err != nil || code != http.StatusServiceUnavailable {
		t.Fatalf("expired identity still served: %d, %v", code, err)
	}
	if backend.ready(t.Context()) == nil || backend.identity.Reload() == nil {
		t.Fatal("expired identity remained available")
	}
	if _, err := backend.dialHTTPS(t, gatewayID); err == nil {
		t.Fatal("expired identity accepted HTTPS")
	}
	if err := authenticateRPC(t.Context(), backend.dialRPC(t, apiID)); err == nil {
		t.Fatal("expired identity accepted gRPC")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !c2.WaitForStateChange(ctx, connectivity.Ready) {
		t.Fatal("expired gRPC connection remained ready")
	}
	if _, err := h2.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatalf("expired HTTPS connection remained open: %v", err)
	}
	checkMTLSConnections(t, reader, newRoot, 0)
}

func TestBackendHTTP2Connection(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider, err := telemetry.Init(t.Context(), telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ca := newTestCA(t, 1)
	backend := startMTLSBackend(t, ca, provider, slog.New(slog.DiscardHandler))
	id := rpcTestIdentity(t, conf.Config{Role: conf.RoleOpenAPIGateway, Discovery: ca.workload(t, "openapi-gateway")})
	cfg, _, err := id.ClientConfig("aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	active := func() (total int64) {
		for _, point := range tlsMetric(t, reader, "ones.tls.connections.active").(metricdata.Sum[int64]).DataPoints {
			total += point.Value
		}
		return total
	}
	for range 3 {
		resp, err := client.Get("https://" + backend.http + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %d", resp.Proto, resp.StatusCode)
		}
		if n := active(); n != 1 {
			t.Fatalf("%d active connections, want the one shared by every stream", n)
		}
	}
	transport.CloseIdleConnections()
	for deadline := time.Now().Add(5 * time.Second); active() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a closed HTTP/2 connection is still counted")
		}
	}
}

func tlsMetric(t *testing.T, reader *sdkmetric.ManualReader, name string) metricdata.Aggregation {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == name {
				return m.Data
			}
		}
	}
	t.Fatalf("missing %s", name)
	return nil
}

func checkTLSRoots(t *testing.T, reader *sdkmetric.ManualReader, roots ...string) {
	t.Helper()
	want, got := map[string]int64{}, map[string]int64{}
	for _, root := range roots {
		want[root] = 1
	}
	for _, point := range tlsMetric(t, reader, "ones.tls.roots.loaded").(metricdata.Gauge[int64]).DataPoints {
		root, _ := point.Attributes.Value("root_fingerprint")
		got[root.AsString()] = point.Value
	}
	if !maps.Equal(got, want) {
		t.Fatalf("loaded roots = %v, want %v", got, want)
	}
}

func checkMTLSConnections(t *testing.T, reader *sdkmetric.ManualReader, root string, want int64) {
	t.Helper()
	// The remote Close and the HTTP StateClosed callback run asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending := map[string]bool{"server/grpc": true, "server/https": true}
		for _, point := range tlsMetric(t, reader, "ones.tls.connections.active").(metricdata.Sum[int64]).DataPoints {
			local, _ := point.Attributes.Value("local_root")
			peerRoot, _ := point.Attributes.Value("peer_root")
			if local.AsString() == root && peerRoot.AsString() == root && point.Value == want {
				dir, _ := point.Attributes.Value("direction")
				transport, _ := point.Attributes.Value("transport")
				delete(pending, dir.AsString()+"/"+transport.AsString())
			}
		}
		if len(pending) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing active series with root %s, count %d: %v", root, want, pending)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
