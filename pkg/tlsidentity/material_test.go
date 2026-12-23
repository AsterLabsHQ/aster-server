package tlsidentity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const testSPIFFE = "spiffe://aster.test/ns/aster/sa/identity"

// leafDNSNames is the DNS SAN list of issued leaves. Tests may clear it.
var leafDNSNames = []string{"aster.identity"}

func testMaterial(t *testing.T, now time.Time) (ca, cert, key []byte) {
	t.Helper()
	return issueMaterial(t, now, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, testSPIFFE)
}

func issueMaterial(t *testing.T, now time.Time, usages []x509.ExtKeyUsage, uris ...string) (ca, cert, key []byte) {
	t.Helper()
	return issueWithRoots(t, now, usages, uris, nil)
}

func issueWithRoots(t *testing.T, now time.Time, usages []x509.ExtKeyUsage, uris []string, rootUsages ...[]x509.ExtKeyUsage) (ca, cert, key []byte) {
	t.Helper()
	generate := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	rootKey, leafKey := generate(), generate()
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: leafDNSNames,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: usages,
	}
	for _, uri := range uris {
		u, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		leaf.URIs = append(leaf.URIs, u)
	}
	sign := func(template *x509.Certificate, k *ecdsa.PrivateKey) []byte {
		der, err := x509.CreateCertificate(rand.Reader, template, root, &k.PublicKey, rootKey)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	der, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	for i, eku := range rootUsages {
		root.SerialNumber = big.NewInt(int64(i + 10))
		root.ExtKeyUsage = eku
		ca = append(ca, sign(root, rootKey)...)
	}
	return ca, sign(leaf, leafKey), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func writeMaterial(t *testing.T, cfg Config, ca, cert, key []byte) {
	t.Helper()
	for path, data := range map[string][]byte{cfg.CA: ca, cfg.Cert: cert, cfg.Key: key} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRejectedReloadPreservesSnapshot(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		CA: filepath.Join(dir, "ca"), Cert: filepath.Join(dir, "cert"), Key: filepath.Join(dir, "key"),
		Server: true, Client: true, Account: "identity",
	}
	now := time.Now()
	ca, cert, key := testMaterial(t, now)
	writeMaterial(t, cfg, ca, cert, key)
	l, cleanup, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	original := l.current.Load()
	check := func(name, reason string, roots, chain, private []byte) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			writeMaterial(t, cfg, roots, chain, private)
			if reason == "read" {
				if err := os.Remove(cfg.Key); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.Reload(); err == nil || err.Error() != reason {
				t.Fatalf("reload error = %v, want %q", err, reason)
			}
			if l.current.Load() != original {
				t.Fatal("invalid material replaced the active snapshot")
			}
		})
	}
	otherCA, _, otherKey := testMaterial(t, now)
	check("unreadable", "read", ca, cert, key)
	check("empty roots", "parse", nil, cert, key)
	check("non-CA in bundle", "parse", slices.Concat(ca, cert), cert, key)
	check("truncated root", "parse", slices.Concat(ca[:50], []byte("\n"), ca), cert, key)
	check("invalid intermediate", "parse", ca, slices.Concat(cert, []byte("broken")), key)
	check("malformed key", "parse", ca, cert, []byte("broken"))
	check("key mismatch", "mismatch", ca, cert, otherKey)
	check("untrusted issuer", "chain", otherCA, cert, key)
	roots, chain, private := testMaterial(t, now.Add(-2*time.Hour))
	check("expired", "expired", roots, chain, private)
	roots, chain, private = testMaterial(t, now.Add(2*time.Hour))
	check("future", "expired", roots, chain, private)
	both := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	for _, tc := range []struct {
		name, reason string
		usages       []x509.ExtKeyUsage
		uris         []string
	}{
		{"server only", "usage", both[:1], []string{testSPIFFE}},
		{"client only", "usage", both[1:], []string{testSPIFFE}},
		{"no EKU", "usage", nil, []string{testSPIFFE}},
		{"missing URI", "san", both, nil},
		{"multiple URIs", "san", both, []string{testSPIFFE, testSPIFFE + "-2"}},
		{"wrong scheme", "san", both, []string{"https://aster.test/ns/aster/sa/identity"}},
		{"other account", "san", both, []string{"spiffe://aster.test/ns/aster/sa/project"}},
	} {
		roots, chain, private := issueMaterial(t, now, tc.usages, tc.uris...)
		check(tc.name, tc.reason, roots, chain, private)
	}
}

func TestSingleUseWithoutURI(t *testing.T) {
	now := time.Now()
	for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
		ca, cert, key := issueMaterial(t, now, []x509.ExtKeyUsage{usage})
		cfg := Config{Server: usage == x509.ExtKeyUsageServerAuth, Client: usage == x509.ExtKeyUsageClientAuth}
		if _, err := parseMaterial(ca, cert, key, cfg, now); err != nil {
			t.Errorf("single usage %d: %v", usage, err)
		}
	}
}

func TestRootFingerprintByUsage(t *testing.T) {
	// Same issuer key and subject, but each trust anchor allows only one EKU.
	now := time.Now()
	both := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	ca, cert, key := issueWithRoots(t, now, both, []string{testSPIFFE}, both[:1], both[1:])
	s, err := parseMaterial(ca, cert, key, Config{Server: true, Client: true, Account: "identity"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.fingerprints) != 2 || s.serverRoot != s.fingerprints[0] || s.clientRoot != s.fingerprints[1] {
		t.Fatalf("server root %s, client root %s, bundle %v", s.serverRoot, s.clientRoot, s.fingerprints)
	}
}

func TestServerDNSNames(t *testing.T) {
	now := time.Now()
	both := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	ca, cert, key := issueMaterial(t, now, both, testSPIFFE)
	cfg := Config{Server: true, Client: true, Account: "identity", RequireDNS: true, DNSNames: []string{"aster.identity"}}
	if _, err := parseMaterial(ca, cert, key, cfg, now); err != nil {
		t.Fatal(err)
	}
	cfg.DNSNames = []string{"aster.other"}
	if _, err := parseMaterial(ca, cert, key, cfg, now); err == nil || err.Error() != "san" {
		t.Fatalf("missing required DNS name: %v", err)
	}
	leafDNSNames = nil
	t.Cleanup(func() { leafDNSNames = []string{"aster.identity"} })
	ca, cert, key = issueMaterial(t, now, both, testSPIFFE)
	cfg.DNSNames = nil
	if _, err := parseMaterial(ca, cert, key, cfg, now); err == nil || err.Error() != "san" {
		t.Fatalf("server leaf without DNS SAN: %v", err)
	}
	// A client-only identity needs no DNS SAN.
	cfg.Server, cfg.RequireDNS = false, false
	if _, err := parseMaterial(ca, cert, key, cfg, now); err != nil {
		t.Fatal(err)
	}
}

func TestChainExpiryBoundsIdentity(t *testing.T) {
	now := time.Now()
	generate := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	rootKey, leafKey := generate(), generate()
	// The root expires 90 minutes before the leaf.
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "short CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(30 * time.Minute),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{"aster.identity"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	encode := func(template *x509.Certificate, k *ecdsa.PrivateKey) ([]byte, *x509.Certificate) {
		der, err := x509.CreateCertificate(rand.Reader, template, root, &k.PublicKey, rootKey)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), parsed
	}
	ca, parsedRoot := encode(root, rootKey)
	cert, _ := encode(leaf, leafKey)
	der, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	s, err := parseMaterial(ca, cert, key, Config{Server: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !s.notAfter.Equal(parsedRoot.NotAfter) {
		t.Fatalf("identity usable until %v, want the root's NotAfter %v", s.notAfter, parsedRoot.NotAfter)
	}
	if _, err := parseMaterial(ca, cert, key, Config{Server: true}, now.Add(time.Hour)); err == nil || err.Error() != "chain" {
		t.Fatalf("expired root accepted: %v", err)
	}
}

func TestLongestChainSetsLocalRoot(t *testing.T) {
	for _, tc := range []struct {
		name             string
		oldRoot, newRoot time.Duration
	}{
		{"old root expires before the leaf", 30 * time.Minute, 48 * time.Hour},
		// The usual case: the leaf expires first, so both chains end together.
		{"leaf expires before both roots", 24 * time.Hour, 48 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) { checkRolloverRoots(t, tc.oldRoot, tc.newRoot) })
	}
}

func checkRolloverRoots(t *testing.T, oldLifetime, newLifetime time.Duration) {
	// cert-manager can renew a CA with the same key and subject. During the
	// rollover the leaf verifies under both roots; the old one expires first.
	now := time.Now()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := func(serial int64, lifetime time.Duration) ([]byte, *x509.Certificate) {
		template := &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "rolling CA"},
			NotBefore: now.Add(-time.Hour), NotAfter: now.Add(lifetime),
			IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &rootKey.PublicKey, rootKey)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), parsed
	}
	oldPEM, oldRoot := root(1, oldLifetime)
	newPEM, newRoot := root(2, newLifetime)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(3), DNSNames: []string{"aster.identity"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, newRoot, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	parsedLeaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	// Put the old root first so the first verified chain is not the answer.
	s, err := parseMaterial(slices.Concat(oldPEM, newPEM), cert, key, Config{Server: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := fingerprint(newRoot); s.serverRoot != want || len(s.fingerprints) != 2 {
		t.Fatalf("local root %s, want the longer-lived root %s", s.serverRoot, want)
	}
	if !s.notAfter.Equal(parsedLeaf.NotAfter) {
		t.Fatalf("identity usable until %v, want the leaf's NotAfter %v", s.notAfter, parsedLeaf.NotAfter)
	}
	// A peer's verified chains come in the verifier's order.
	pool := x509.NewCertPool()
	pool.AddCert(oldRoot)
	pool.AddCert(newRoot)
	chains, err := parsedLeaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now})
	if err != nil || len(chains) != 2 {
		t.Fatalf("want two verified chains, got %d: %v", len(chains), err)
	}
	for _, order := range [][][]*x509.Certificate{chains, {chains[1], chains[0]}} {
		if best, _ := longestChain(order); fingerprint(best[len(best)-1]) != fingerprint(newRoot) {
			t.Fatal("peer chain choice depends on the verifier's order")
		}
	}
}
