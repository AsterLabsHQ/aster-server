package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"

	"google.golang.org/grpc/credentials"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/tlsidentity"
)

// NewBackendIdentity provides one watcher shared by both business transports.
func NewBackendIdentity(cfg conf.Config, logger *slog.Logger, p *telemetry.Provider) (*tlsidentity.Loader, func(), error) {
	d := cfg.Discovery
	if !d.UsesRPC() {
		return nil, func() {}, nil
	}
	k8s := d.Mode == conf.DiscoveryK8s
	account := ""
	if k8s {
		account = string(cfg.Role)
	}
	var names []string
	if cfg.Role == conf.RoleIdentity {
		// Callers verify this fixed name on every identity RPC handshake.
		names = []string{conf.RoleIdentity.ServiceName()}
	}
	return tlsidentity.New(tlsidentity.Config{
		CA: d.CA, Cert: d.Cert, Key: d.Key, Account: account,
		Server: k8s || cfg.Role == conf.RoleIdentity,
		Client: k8s || cfg.Role != conf.RoleIdentity,
		// In k8s mode the gateways verify each backend's Service DNS name.
		RequireDNS: k8s, DNSNames: names,
	}, logger, p)
}

// A reload can occur between ClientHello and the first request. Keep the
// selected root until StateActive, or discard it if the handshake fails.
type httpsTracker struct {
	identity *tlsidentity.Loader
	pending  sync.Map // raw connection -> local root fingerprint
}

func (h *httpsTracker) selected(raw net.Conn, root string) { h.pending.Store(raw, root) }

func (h *httpsTracker) connState(conn net.Conn, state http.ConnState) {
	secure, ok := conn.(*tls.Conn)
	if !ok {
		return
	}
	raw := secure.NetConn()
	switch state {
	case http.StateActive:
		if root, first := h.pending.LoadAndDelete(raw); first {
			if err := h.identity.Track(raw, secure.ConnectionState(), root.(string), "server", "https"); err != nil {
				_ = raw.Close()
			}
		}
	case http.StateClosed, http.StateHijacked:
		h.pending.Delete(raw)
		h.identity.Untrack(raw)
	}
}

type rpcCredentials struct{ identity *tlsidentity.Loader }

func newRPCCredentials(id *tlsidentity.Loader) credentials.TransportCredentials {
	return rpcCredentials{id}
}

func (c rpcCredentials) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "tls", SecurityVersion: "1.3", ServerName: conf.RoleIdentity.ServiceName()}
}

func (c rpcCredentials) Clone() credentials.TransportCredentials { return c }

func (c rpcCredentials) OverrideServerName(name string) error {
	if name != conf.RoleIdentity.ServiceName() {
		return errors.New("identity RPC server name is fixed")
	}
	return nil
}

func (c rpcCredentials) ClientHandshake(ctx context.Context, _ string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	name := conf.RoleIdentity.ServiceName()
	cfg, root, err := c.identity.ClientConfig(name)
	if err != nil {
		return nil, nil, err
	}
	// grpc-go derives ServerName from the authority argument on each handshake.
	conn, auth, err := credentials.NewTLS(cfg).ClientHandshake(ctx, name, raw)
	if err != nil {
		return nil, nil, err
	}
	return c.track(raw, conn, auth, root, "client")
}

func (c rpcCredentials) ServerHandshake(raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	var root string
	cfg := c.identity.ServerConfig(func(_ net.Conn, selected string) { root = selected })
	conn, auth, err := credentials.NewTLS(cfg).ServerHandshake(raw)
	if err != nil {
		return nil, nil, err
	}
	return c.track(raw, conn, auth, root, "server")
}

func (c rpcCredentials) track(raw, conn net.Conn, auth credentials.AuthInfo, root, direction string) (net.Conn, credentials.AuthInfo, error) {
	state := auth.(credentials.TLSInfo).State
	if err := c.identity.Track(raw, state, root, direction, "grpc"); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return &rpcConn{Conn: conn, raw: raw, identity: c.identity}, auth, nil
}

type rpcConn struct {
	net.Conn
	raw      net.Conn
	identity *tlsidentity.Loader
}

func (c *rpcConn) Close() error {
	err := c.Conn.Close()
	c.identity.Untrack(c.raw)
	return err
}
