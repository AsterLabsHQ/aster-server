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
	dir := t.TempDir()
	cfg := conf.DiscoveryConfig{
		Mode: conf.DiscoveryDynamic, GRPCAddr: "127.0.0.1:0",
		CA: filepath.Join(dir, "ca"), Cert: filepath.Join(dir, "cert"), Key: filepath.Join(dir, "key"),
	}
	issueRPCIdentity(t, cfg, 1)
	return cfg
}

func issueRPCIdentity(t *testing.T, cfg conf.DiscoveryConfig, serial int64) {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	write := func(path, kind string, der []byte, err error) {
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
	}
	caKey, leafKey := key(), key()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(100 + serial), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(serial), NotBefore: ca.NotBefore, NotAfter: time.Now().Add(time.Hour),
		DNSNames:    []string{"aster.identity", "identity.test.svc"},
		URIs:        []*url.URL{{Scheme: "spiffe", Host: "aster.test", Path: "/ns/test/sa/identity"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	write(cfg.CA, "CERTIFICATE", der, err)
	der, err = x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	write(cfg.Cert, "CERTIFICATE", der, err)
	der, err = x509.MarshalPKCS8PrivateKey(leafKey)
	write(cfg.Key, "PRIVATE KEY", der, err)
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

func TestBackendMTLSRotationAndExpiry(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider, err := telemetry.Init(t.Context(), telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	cfg := httpRoleConfig(t, conf.RoleIdentity)
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Discovery = rpcTestConfig(t)
	cfg.Discovery.Mode = conf.DiscoveryK8s
	var offset atomic.Int64
	logger := slog.New(slog.DiscardHandler)
	id, stop, err := tlsidentity.New(tlsidentity.Config{
		CA: cfg.Discovery.CA, Cert: cfg.Discovery.Cert, Key: cfg.Discovery.Key,
		Server: true, Client: true, RequireSPIFFE: true,
		Now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) },
	}, logger, provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	accounts := &rpcAccounts{}
	deps := Config{Identity: accounts, TenantLookup: accounts, HealthCheck: func(context.Context) error { return nil }}
	backend, cleanup, err := NewBackendHTTPServer(cfg, deps, logger, discovery.Discovery{}, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	rpc, err := newIdentityRPC(cfg, deps, id)
	if err != nil {
		t.Fatal(err)
	}
	httpAddr := startMTLSServer(t, backend, "https")
	rpcAddr := startMTLSServer(t, rpc, "grpcs")
	if err := backend.ready(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Reuse the credentials object, just as a reconnecting gRPC channel does.
	creds := newRPCCredentials(id)
	dialRPC := func() *grpc.ClientConn {
		t.Helper()
		c, err := grpc.NewClient("passthrough:///"+rpcAddr, grpc.WithTransportCredentials(creds))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	dialHTTPS := func(c *tls.Config) *tls.Conn {
		t.Helper()
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", httpAddr, c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	check := func(c *grpc.ClientConn, h *tls.Conn, serial int64) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var p peer.Peer
		_, err := pb.NewIdentityClient(c).Authenticate(ctx, &pb.AuthenticateRequest{
			Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"},
		}, grpc.Peer(&p))
		if err != nil {
			t.Fatal(err)
		}
		if got := p.AuthInfo.(credentials.TLSInfo).State.PeerCertificates[0].SerialNumber.Int64(); got != serial {
			t.Fatalf("gRPC serial = %d, want %d", got, serial)
		}
		if err := h.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(h, "GET /healthz HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(h), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("HTTPS health = %d, %v", resp.StatusCode, err)
		}
		if got := h.ConnectionState().PeerCertificates[0].SerialNumber.Int64(); got != serial {
			t.Fatalf("HTTPS serial = %d, want %d", got, serial)
		}
	}
	old, oldRoot, err := id.ClientConfig("aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	anonymous := old.Clone()
	anonymous.Certificates = nil
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: anonymous}, Timeout: 5 * time.Second}
	if resp, err := client.Get("https://" + httpAddr + "/healthz"); err == nil {
		resp.Body.Close()
		t.Fatal("HTTPS accepted a client without a certificate")
	}
	c1, h1 := dialRPC(), dialHTTPS(old)
	check(c1, h1, 1)
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reload := func() {
		t.Helper()
		if err := id.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	// Distribute both anchors before rotating either end of the channel.
	nextFiles := cfg.Discovery
	dir := t.TempDir()
	nextFiles.CA, nextFiles.Cert, nextFiles.Key = filepath.Join(dir, "ca"), filepath.Join(dir, "cert"), filepath.Join(dir, "key")
	issueRPCIdentity(t, nextFiles, 2)
	newCA := read(nextFiles.CA)
	block, _ := pem.Decode(newCA)
	hash := sha256.Sum256(block.Bytes)
	newRoot := hex.EncodeToString(hash[:])
	checkTLSRoots(t, reader, oldRoot)
	write(cfg.Discovery.CA, slices.Concat(read(cfg.Discovery.CA), newCA))
	reload()
	checkTLSRoots(t, reader, oldRoot, newRoot)
	if _, root, err := id.ClientConfig("aster.identity"); err != nil || root != oldRoot {
		t.Fatalf("bundle update changed leaf root: %v, %v", root, err)
	}
	write(cfg.Discovery.Cert, read(nextFiles.Cert))
	write(cfg.Discovery.Key, read(nextFiles.Key))
	reload()
	next, nextRoot, err := id.ClientConfig("aster.identity")
	if err != nil || nextRoot != newRoot {
		t.Fatalf("root did not change: %v", err)
	}
	c2, h2 := dialRPC(), dialHTTPS(next)
	check(c2, h2, 2)
	check(c1, h1, 1)
	checkMTLSConnections(t, reader, oldRoot, 1)
	checkMTLSConnections(t, reader, nextRoot, 1)
	if err := c1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h1.Close(); err != nil {
		t.Fatal(err)
	}
	checkMTLSConnections(t, reader, oldRoot, 0)
	write(cfg.Discovery.CA, newCA)
	reload()
	checkTLSRoots(t, reader, nextRoot)
	check(c2, h2, 2)
	checkMTLSConnections(t, reader, nextRoot, 1)

	// Keep the probe client's clock real so the server must reject the handshake.
	probe := next.Clone()
	probe.Time = nil
	offset.Store(int64(90 * time.Minute))
	if backend.ready(t.Context()) == nil || id.Reload() == nil {
		t.Fatal("expired identity remained available")
	}
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", httpAddr, probe); err == nil {
		conn.Close()
		t.Fatal("expired identity accepted HTTPS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := pb.NewIdentityClient(dialRPC()).Authenticate(ctx, &pb.AuthenticateRequest{
		Host: "localhost", Credential: &pb.AuthenticateRequest_Session{Session: "ones_member_fixture"},
	}); err == nil {
		t.Fatal("expired identity accepted gRPC")
	}
	if !c2.WaitForStateChange(ctx, connectivity.Ready) {
		t.Fatal("expired gRPC connection remained ready")
	}
	if _, err := h2.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatalf("expired HTTPS connection remained open: %v", err)
	}
	checkMTLSConnections(t, reader, oldRoot, 0)
	checkMTLSConnections(t, reader, nextRoot, 0)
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
		pending := map[string]bool{"server/grpc": true, "client/grpc": true, "server/https": true}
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
