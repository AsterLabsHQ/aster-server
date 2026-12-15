package tlsidentity

import (
	"crypto/tls"
	"errors"
	"net"
	"time"
)

// Track registers the underlying socket after authentication. Using the raw
// socket lets expiry interrupt I/O without waiting for TLS close_notify.
func (l *Loader) Track(conn net.Conn, state tls.ConnectionState, localRoot, direction, transport string) error {
	if !state.HandshakeComplete || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 || localRoot == "" {
		return errors.New("unverified TLS connection")
	}
	chain := state.VerifiedChains[0]
	tags := labels{direction, transport, localRoot, fingerprint(chain[len(chain)-1])}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped || l.Check() != nil {
		return errExpired
	}
	if _, ok := l.active[conn]; !ok {
		l.active[conn] = tags
		l.metrics.handshake(tags)
		l.metrics.connection(1, tags)
	}
	return nil
}

// Untrack is idempotent, including after a forced close.
func (l *Loader) Untrack(conn net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if tags, ok := l.active[conn]; ok {
		delete(l.active, conn)
		l.metrics.connection(-1, tags)
	}
}

func (l *Loader) expire() {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	// A timer for an older certificate may race a successful reload, and the
	// wall clock can move back after the timer was armed. Re-arm for the
	// current snapshot either way.
	if s, err := l.validSnapshot(); err == nil {
		if l.expiry != nil {
			l.expiry.Stop()
		}
		l.expiry = time.AfterFunc(s.notAfter.Sub(l.cfg.Now()), l.expire)
		l.mu.Unlock()
		return
	}
	stale := l.active
	l.active = make(map[net.Conn]labels)
	l.mu.Unlock()
	for conn, tags := range stale {
		_ = conn.Close()
		l.metrics.connection(-1, tags)
	}
}
