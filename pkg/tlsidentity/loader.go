// Package tlsidentity reloads a process's mutual TLS identity and trust bundle.
package tlsidentity

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

const pollInterval = 30 * time.Second

type Config struct {
	CA, Cert, Key  string
	Server, Client bool
	// Account is the service account that the leaf's only URI SAN must name:
	// spiffe://<trust domain>/ns/<namespace>/sa/<account>. Empty skips the check.
	Account string
	// RequireDNS asks a server leaf for at least one DNS SAN. DNSNames must
	// each verify against the leaf, such as the fixed identity RPC name.
	RequireDNS bool
	DNSNames   []string
	Now        func() time.Time // defaults to time.Now
}

type Loader struct {
	cfg     Config
	logger  *slog.Logger
	metrics instruments
	current atomic.Pointer[snapshot]

	reloadMu sync.Mutex
	hashes   [3][sha256.Size]byte
	mu       sync.Mutex
	expiry   *time.Timer
	active   map[net.Conn]labels
	stopped  bool
}

// New validates the initial identity synchronously. Cleanup joins the poller.
func New(cfg Config, logger *slog.Logger, p *telemetry.Provider) (*Loader, func(), error) {
	return newLoader(cfg, logger, p, pollInterval)
}

func newLoader(cfg Config, logger *slog.Logger, p *telemetry.Provider, interval time.Duration) (*Loader, func(), error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	l := &Loader{cfg: cfg, logger: logger, active: make(map[net.Conn]labels)}
	if err := l.registerMetrics(p); err != nil {
		return nil, nil, err
	}
	if err := l.Reload(); err != nil {
		l.metrics.unregister()
		return nil, nil, err
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = l.Reload()
			}
		}
	}()
	return l, sync.OnceFunc(func() {
		close(stop)
		<-done
		l.mu.Lock()
		l.stopped = true
		l.expiry.Stop()
		l.mu.Unlock()
		l.metrics.unregister()
	}), nil
}

// Reload also permits an immediate refresh after a file change notification.
func (l *Loader) Reload() error {
	l.reloadMu.Lock()
	defer l.reloadMu.Unlock()
	s, err := l.load()
	if err != nil {
		l.expire()
		l.metrics.reload("failed", err.Error())
		l.logger.Warn("TLS identity reload failed", "reason", err.Error())
		return err
	}
	if s != nil {
		l.metrics.reload("ok", "")
		leaf := s.pair.Leaf
		attrs := []any{"not_after", s.notAfter, "roots", s.fingerprints}
		if len(leaf.URIs) != 0 {
			attrs = append(attrs, "uri_san", leaf.URIs[0].String())
		}
		l.logger.Info("TLS identity loaded", attrs...)
	}
	return nil
}

var errExpired = errors.New("expired")

func (l *Loader) load() (*snapshot, error) {
	var files [3][]byte
	var hashes [3][sha256.Size]byte
	for i, path := range [...]string{l.cfg.CA, l.cfg.Cert, l.cfg.Key} {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.New("read")
		}
		files[i], hashes[i] = b, sha256.Sum256(b)
	}
	if hashes == l.hashes && l.current.Load() != nil {
		// The wall clock can move back into the validity window after expiry
		// fired. Keep a timer armed for whatever snapshot is valid again.
		if err := l.Check(); err != nil {
			return nil, err
		}
		l.rearm()
		return nil, nil
	}
	s, err := parseMaterial(files[0], files[1], files[2], l.cfg, l.cfg.Now())
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	remaining := s.notAfter.Sub(l.cfg.Now())
	if remaining <= 0 || l.stopped {
		return nil, errExpired
	}
	l.hashes = hashes
	l.current.Store(s)
	// Expiry is independent of the next poll, including a slow file read.
	if l.expiry != nil {
		l.expiry.Stop()
	}
	l.expiry = time.AfterFunc(remaining, l.expire)
	return s, nil
}

func (l *Loader) validSnapshot() (*snapshot, error) {
	s := l.current.Load()
	now := l.cfg.Now()
	if s == nil || now.Before(s.pair.Leaf.NotBefore) || !now.Before(s.notAfter) {
		return nil, errExpired
	}
	return s, nil
}

// Check is the readiness probe. A failed refresh leaves a valid snapshot usable.
func (l *Loader) Check() error {
	_, err := l.validSnapshot()
	return err
}

// Caller returns the service account of a verified peer, or "" for a peer
// outside this workload's own trust domain and namespace. It fails once the
// local identity has expired, even on a connection that is still open.
func (l *Loader) Caller(state tls.ConnectionState) (string, error) {
	s, err := l.validSnapshot()
	if err != nil {
		return "", err
	}
	if len(state.VerifiedChains) == 0 || s.scope == "" {
		return "", nil
	}
	scope, account := workload(state.VerifiedChains[0][0])
	if scope != s.scope {
		return "", nil
	}
	return account, nil
}

// ServerConfig reports the exact local root selected for each handshake.
// The callback receives the underlying connection, before authentication.
func (l *Loader) ServerConfig(selected func(net.Conn, string), protocols ...string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
		ClientAuth: tls.RequireAndVerifyClientCert, NextProtos: protocols,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			s, err := l.validSnapshot()
			if err != nil {
				return nil, err
			}
			if s.serverRoot == "" {
				return nil, errors.New("usage")
			}
			if selected != nil {
				selected(hello.Conn, s.serverRoot)
			}
			return &tls.Config{
				MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
				ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: s.roots,
				Certificates: []tls.Certificate{s.pair}, Time: l.cfg.Now, NextProtos: protocols,
			}, nil
		},
	}
}

// ClientConfig must be called for every handshake. The root belongs to the
// same snapshot as the presented certificate, even if a reload races the dial.
func (l *Loader) ClientConfig(name string) (*tls.Config, string, error) {
	s, err := l.validSnapshot()
	if err != nil {
		return nil, "", err
	}
	if s.clientRoot == "" {
		return nil, "", errors.New("usage")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, ServerName: name, RootCAs: s.roots,
		Certificates: []tls.Certificate{s.pair}, Time: l.cfg.Now,
	}, s.clientRoot, nil
}
