package tlsidentity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	return Config{
		CA: filepath.Join(dir, "ca"), Cert: filepath.Join(dir, "cert"), Key: filepath.Join(dir, "key"),
		Server: true, Client: true, RequireSPIFFE: true,
	}
}

// verifiedState is the connection state of a handshake that verified the
// current leaf against the current bundle.
func verifiedState(t *testing.T, l *Loader) (tls.ConnectionState, string) {
	t.Helper()
	client, root, err := l.ClientConfig("aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	chains, err := client.Certificates[0].Leaf.Verify(x509.VerifyOptions{
		Roots: client.RootCAs, CurrentTime: l.cfg.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tls.ConnectionState{HandshakeComplete: true, VerifiedChains: chains}, root
}

// activeCount reads the tracked set under the lock that timers write it with.
func activeCount(l *Loader) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active)
}

func TestExpiryTimerFollowsClockChanges(t *testing.T) {
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		var offset atomic.Int64
		cfg.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		ca, cert, key := testMaterial(t, time.Now())
		writeMaterial(t, cfg, ca, cert, key)
		// Keep the poller out of the way. Only the expiry timer may act.
		l, stop, err := newLoader(cfg, nil, nil, 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		conn, peer := net.Pipe()
		defer peer.Close()
		state, root := verifiedState(t, l)
		if err := l.Track(conn, state, root, "server", "grpc"); err != nil {
			t.Fatal(err)
		}
		// The wall clock moves back ten minutes after the timer was armed.
		offset.Store(int64(-10 * time.Minute))
		time.Sleep(time.Hour)
		synctest.Wait()
		if l.Check() != nil || activeCount(l) != 1 {
			t.Fatal("a timer armed for the old clock expired a valid identity")
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if l.Check() == nil || activeCount(l) != 0 {
			t.Fatal("the re-armed timer did not expire the identity")
		}
		if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("socket not closed at expiry: %v", err)
		}
	})
}

func TestHandshakesCountedByRoot(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider, err := telemetry.Init(t.Context(), telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	cfg := testConfig(t)
	ca, cert, key := testMaterial(t, time.Now())
	writeMaterial(t, cfg, ca, cert, key)
	l, stop, err := New(cfg, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	state, root := verifiedState(t, l)
	// Short connections open and close between two collections.
	for range 3 {
		conn, peer := net.Pipe()
		if err := l.Track(conn, state, root, "server", "https"); err != nil {
			t.Fatal(err)
		}
		// Registering the same socket twice is not a second handshake.
		if err := l.Track(conn, state, root, "server", "https"); err != nil {
			t.Fatal(err)
		}
		l.Untrack(conn)
		_ = conn.Close()
		_ = peer.Close()
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	sums := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if data, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, point := range data.DataPoints {
					local, _ := point.Attributes.Value("local_root")
					peerRoot, _ := point.Attributes.Value("peer_root")
					if local.AsString() == root && peerRoot.AsString() == root {
						sums[m.Name] += point.Value
					}
				}
			}
		}
	}
	if sums["ones.tls.handshakes"] != 3 || sums["ones.tls.connections.active"] != 0 {
		t.Fatalf("handshakes %d, active %d; want 3 and 0", sums["ones.tls.handshakes"], sums["ones.tls.connections.active"])
	}
}
