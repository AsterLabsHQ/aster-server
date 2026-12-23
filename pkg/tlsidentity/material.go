package tlsidentity

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

type snapshot struct {
	// notAfter is the end of the shortest verified chain, at most the leaf's NotAfter.
	notAfter     time.Time
	pair         tls.Certificate
	roots        *x509.CertPool
	fingerprints []string
	serverRoot   string
	clientRoot   string
	scope        string // trust domain and namespace, set only with Config.Account
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// pem.Decode skips malformed blocks and arbitrary preambles. Reject either
// so a partial write cannot silently remove a trust anchor or intermediate.
func decodePEM(data []byte) (*pem.Block, []byte, error) {
	begin := []byte("-----BEGIN ")
	block, rest := pem.Decode(data)
	if block == nil || len(block.Headers) != 0 || !bytes.HasPrefix(data, begin) ||
		bytes.Count(data[:len(data)-len(rest)], begin) != 1 {
		return nil, nil, errors.New("parse")
	}
	return block, bytes.TrimSpace(rest), nil
}

func certificates(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	data = bytes.TrimSpace(data)
	for {
		block, rest, err := decodePEM(data)
		if err != nil || block.Type != "CERTIFICATE" {
			return nil, errors.New("parse")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("parse")
		}
		certs = append(certs, cert)
		if len(rest) == 0 {
			return certs, nil
		}
		data = rest
	}
}

// longestChain returns the verified chain that stays valid longest, with
// the end of its validity. On a tie it prefers the root that expires later.
// A leaf usually expires before both roots of a same-key or cross-signed
// rollover, so without the tie-break the bundle order would pick the old root.
func longestChain(chains [][]*x509.Certificate) ([]*x509.Certificate, time.Time) {
	var best []*x509.Certificate
	var usable time.Time
	for _, c := range chains {
		end := c[0].NotAfter
		for _, cert := range c[1:] {
			if cert.NotAfter.Before(end) {
				end = cert.NotAfter
			}
		}
		if best == nil || end.After(usable) ||
			end.Equal(usable) && c[len(c)-1].NotAfter.After(best[len(best)-1].NotAfter) {
			best, usable = c, end
		}
	}
	return best, usable
}

var workloadURI = regexp.MustCompile(`^(spiffe://[a-z0-9._-]+/ns/[a-z0-9-]+)/sa/([a-z0-9.-]+)$`)

// workload splits the only URI SAN into its scope and service account. Both
// are empty unless the leaf has exactly one well-formed workload URI.
func workload(leaf *x509.Certificate) (scope, account string) {
	if len(leaf.URIs) != 1 {
		return "", ""
	}
	m := workloadURI.FindStringSubmatch(leaf.URIs[0].String())
	if m == nil {
		return "", ""
	}
	return m[1], m[2]
}

func parseMaterial(ca, cert, key []byte, cfg Config, now time.Time) (*snapshot, error) {
	roots, err := certificates(ca)
	if err != nil {
		return nil, err
	}
	s := &snapshot{roots: x509.NewCertPool()}
	for _, root := range roots {
		if !root.IsCA {
			return nil, errors.New("parse")
		}
		s.roots.AddCert(root)
		if fp := fingerprint(root); !slices.Contains(s.fingerprints, fp) {
			s.fingerprints = append(s.fingerprints, fp)
		}
	}
	chain, err := certificates(cert)
	if err != nil {
		return nil, err
	}
	key = bytes.TrimSpace(key)
	if _, rest, err := decodePEM(key); err != nil || len(rest) != 0 {
		return nil, errors.New("parse")
	}
	s.pair, err = tls.X509KeyPair(bytes.TrimSpace(cert), key)
	if err != nil {
		// crypto/tls does not expose a typed mismatch error.
		if strings.Contains(err.Error(), "does not match") {
			return nil, errors.New("mismatch")
		}
		return nil, errors.New("parse")
	}
	leaf := chain[0]
	s.pair.Leaf = leaf
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, errExpired
	}
	if cfg.Account != "" {
		scope, account := workload(leaf)
		if account != cfg.Account {
			return nil, errors.New("san")
		}
		s.scope = scope
	}
	// A server leaf without the name its callers verify would pass every local
	// check, yet fail each new client handshake.
	if cfg.Server && cfg.RequireDNS && len(leaf.DNSNames) == 0 {
		return nil, errors.New("san")
	}
	for _, name := range cfg.DNSNames {
		if leaf.VerifyHostname(name) != nil {
			return nil, errors.New("san")
		}
	}
	opts := x509.VerifyOptions{Roots: s.roots, Intermediates: x509.NewCertPool(), CurrentTime: now}
	for _, intermediate := range chain[1:] {
		opts.Intermediates.AddCert(intermediate)
	}
	// Verify accepts ANY requested usage and treats a missing EKU as
	// unrestricted. Require each requested EKU explicitly and verify its chain.
	var usages []x509.ExtKeyUsage
	if cfg.Server {
		usages = append(usages, x509.ExtKeyUsageServerAuth)
	}
	if cfg.Client {
		usages = append(usages, x509.ExtKeyUsageClientAuth)
	}
	if leaf.IsCA || len(usages) == 0 || (leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return nil, errors.New("usage")
	}
	for _, usage := range usages {
		if !slices.Contains(leaf.ExtKeyUsage, usage) {
			return nil, errors.New("usage")
		}
		opts.KeyUsages = []x509.ExtKeyUsage{usage}
		chains, err := leaf.Verify(opts)
		if err != nil {
			return nil, errors.New("chain")
		}
		// An intermediate or root can expire before the leaf. Keep the identity
		// only while some verified chain for every usage is still valid, and
		// report the root of that same chain.
		best, usable := longestChain(chains)
		if s.notAfter.IsZero() || usable.Before(s.notAfter) {
			s.notAfter = usable
		}
		// Cross-signed chains can terminate at different roots for each EKU.
		root := fingerprint(best[len(best)-1])
		if usage == x509.ExtKeyUsageServerAuth {
			s.serverRoot = root
		} else {
			s.clientRoot = root
		}
	}
	return s, nil
}
