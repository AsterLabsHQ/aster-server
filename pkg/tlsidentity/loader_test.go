package tlsidentity

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestPollAndExpiryBetweenTicks(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		CA: filepath.Join(dir, "ca"), Cert: filepath.Join(dir, "cert"), Key: filepath.Join(dir, "key"),
		Server: true, Client: true, Account: "identity",
	}
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ca, cert, key := testMaterial(t, now)
		writeMaterial(t, cfg, ca, cert, key)
		l, stop, err := newLoader(cfg, nil, nil, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		synctest.Wait()
		server := l.ServerConfig(nil)
		get := func() *tls.Config {
			t.Helper()
			c, err := server.GetConfigForClient(&tls.ClientHelloInfo{})
			if err != nil {
				t.Fatal(err)
			}
			if !server.SessionTicketsDisabled || !c.SessionTicketsDisabled || c.MinVersion != tls.VersionTLS13 ||
				c.ClientAuth != tls.RequireAndVerifyClientCert || c.ClientCAs == nil {
				t.Fatal("invalid mutual TLS server settings")
			}
			return c
		}
		first := get()
		// The replacement expires at t=15, halfway between polls.
		ca, cert, key = testMaterial(t, now.Add(15*time.Second-time.Hour))
		writeMaterial(t, cfg, ca, cert, key)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		second := get()
		if first.Certificates[0].Leaf.Equal(second.Certificates[0].Leaf) {
			t.Fatal("poll did not replace the leaf")
		}
		client, root, err := l.ClientConfig("aster.identity")
		if err != nil || client.ClientSessionCache != nil || client.InsecureSkipVerify || client.MinVersion != tls.VersionTLS13 {
			t.Fatalf("invalid TLS client settings: %v", err)
		}
		chains, err := second.Certificates[0].Leaf.Verify(x509.VerifyOptions{Roots: client.RootCAs, CurrentTime: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		conn, peer := net.Pipe()
		defer conn.Close()
		defer peer.Close()
		state := tls.ConnectionState{HandshakeComplete: true, VerifiedChains: chains}
		if err := l.Track(conn, state, root, "client", "grpc"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if l.Check() == nil || len(l.active) != 0 {
			t.Fatal("expiry waited for the next poll")
		}
		if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("socket not closed at expiry: %v", err)
		}
		if _, err := server.GetConfigForClient(&tls.ClientHelloInfo{}); err == nil {
			t.Fatal("expired server config")
		}
		if _, _, err := l.ClientConfig("aster.identity"); err == nil {
			t.Fatal("expired client config")
		}
	})
}

func TestCallerScope(t *testing.T) {
	cfg := testConfig(t)
	now := time.Now()
	cfg.Now = func() time.Time { return now }
	ca, cert, key := testMaterial(t, now)
	writeMaterial(t, cfg, ca, cert, key)
	l, stop, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	both := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	peer := func(uris ...string) tls.ConnectionState {
		t.Helper()
		_, chain, _ := issueMaterial(t, now, both, uris...)
		certs, err := certificates(chain)
		if err != nil {
			t.Fatal(err)
		}
		return tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{certs}}
	}
	const project = "spiffe://aster.test/ns/aster/sa/project"
	for _, tc := range []struct {
		name, want string
		state      tls.ConnectionState
	}{
		{"same scope", "project", peer(project)},
		{"other namespace", "", peer("spiffe://aster.test/ns/other/sa/project")},
		{"other trust domain", "", peer("spiffe://other.test/ns/aster/sa/project")},
		{"no URI", "", peer()},
		{"two URIs", "", peer(project, project+"-worker")},
		{"unverified", "", tls.ConnectionState{}},
	} {
		if got, err := l.Caller(tc.state); err != nil || got != tc.want {
			t.Errorf("%s: caller = %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
	now = now.Add(48 * time.Hour)
	if _, err := l.Caller(peer(project)); err == nil {
		t.Error("an expired identity still named its callers")
	}
}
