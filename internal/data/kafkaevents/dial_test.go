package kafkaevents

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type testAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestAuthority(t *testing.T, name string) testAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testAuthority{cert: cert, key: key}
}

func (authority testAuthority) issue(t *testing.T, name string, usage x509.ExtKeyUsage) (cert, key []byte) {
	t.Helper()
	leaf, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2),
		Subject: pkix.Name{CommonName: name}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}, authority.cert, &leaf.PublicKey, authority.key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(leaf)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
}

func (authority testAuthority) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.cert.Raw})
}

func writeTLSFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestKafkaDialUsesRenewedCertificates(t *testing.T) {
	clients, firstBroker, nextBroker := newTestAuthority(t, "clients"), newTestAuthority(t, "broker"), newTestAuthority(t, "next broker")
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(clients.cert)
	serve := func(authority testAuthority) (string, <-chan string) {
		t.Helper()
		cert, key := authority.issue(t, "kafka", x509.ExtKeyUsageServerAuth)
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			t.Fatal(err)
		}
		listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12,
			Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientRoots})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		callers := make(chan string, 1)
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				peer := conn.(*tls.Conn)
				if peer.HandshakeContext(context.Background()) == nil {
					callers <- peer.ConnectionState().PeerCertificates[0].Subject.CommonName
				}
				_ = conn.Close()
			}
		}()
		return listener.Addr().String(), callers
	}

	dir := t.TempDir()
	env := map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CA": filepath.Join(dir, "ca.crt"),
		"ONES_KAFKA_CERT": filepath.Join(dir, "user.crt"), "ONES_KAFKA_KEY": filepath.Join(dir, "user.key")}
	replace := func(broker testAuthority, name string) {
		cert, key := clients.issue(t, name, x509.ExtKeyUsageClientAuth)
		writeTLSFile(t, env["ONES_KAFKA_CA"], broker.pem())
		writeTLSFile(t, env["ONES_KAFKA_CERT"], cert)
		writeTLSFile(t, env["ONES_KAFKA_KEY"], key)
	}
	replace(firstBroker, "relay-1")
	files, err := loadTLS(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	expect := func(address string, callers <-chan string, want string) {
		t.Helper()
		conn, err := files.dial(t.Context(), "tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		select {
		case got := <-callers:
			if got != want {
				t.Fatalf("the broker saw certificate %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the broker saw no client certificate")
		}
	}
	firstAddress, firstCallers := serve(firstBroker)
	expect(firstAddress, firstCallers, "relay-1")
	replace(nextBroker, "relay-2")
	nextAddress, nextCallers := serve(nextBroker)
	expect(nextAddress, nextCallers, "relay-2")
	var unknown x509.UnknownAuthorityError
	if _, err := files.dial(t.Context(), "tcp", firstAddress); !errors.As(err, &unknown) {
		t.Fatalf("a broker of the replaced authority was accepted: %v", err)
	}
}

func TestLoadKafkaTLS(t *testing.T) {
	authority := newTestAuthority(t, "clients")
	cert, key := authority.issue(t, "relay", x509.ExtKeyUsageClientAuth)
	_, otherKey := authority.issue(t, "relay", x509.ExtKeyUsageClientAuth)
	dir := t.TempDir()
	path := func(name string, data []byte) string {
		file := filepath.Join(dir, name)
		writeTLSFile(t, file, data)
		return file
	}
	ca, crt, private := path("ca.crt", authority.pem()), path("user.crt", cert), path("user.key", key)
	for _, test := range []struct {
		name  string
		env   map[string]string
		used  bool
		valid bool
	}{
		{name: "off", valid: true},
		{name: "public authorities", env: map[string]string{"ONES_KAFKA_TLS": "1"}, used: true, valid: true},
		{name: "private authority", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CA": ca}, used: true, valid: true},
		{name: "client certificate", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CA": ca, "ONES_KAFKA_CERT": crt, "ONES_KAFKA_KEY": private}, used: true, valid: true},
		{name: "files without TLS", env: map[string]string{"ONES_KAFKA_CA": ca}},
		{name: "certificate without key", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CERT": crt}},
		{name: "key of another certificate", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CERT": crt, "ONES_KAFKA_KEY": path("other.key", otherKey)}},
		{name: "missing file", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CA": filepath.Join(dir, "missing")}},
		{name: "authority without PEM", env: map[string]string{"ONES_KAFKA_TLS": "1", "ONES_KAFKA_CA": path("empty.crt", []byte("none"))}},
		{name: "unknown mode", env: map[string]string{"ONES_KAFKA_TLS": "yes"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			files, err := loadTLS(func(key string) string { return test.env[key] })
			if (err == nil) != test.valid || (files != nil) != test.used {
				t.Fatalf("got files %+v and error %v", files, err)
			}
		})
	}
}
