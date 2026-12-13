package identity

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

// Site describes the already resolved public address, including its organization.
type Site struct {
	TenantID string
	Origin   string
	Account  bool
	Single   bool
}

func directAuthPeer(request *http.Request) (netip.Addr, string) {
	remote := strings.TrimSpace(request.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		remote = host
	}
	peer, _ := netip.ParseAddr(remote)
	return peer.WithZone("").Unmap(), remote
}

// RequestHost uses the original Host preserved by the edge proxy.
// A trusted peer's forwarding header may corroborate that authority.
func RequestHost(request *http.Request, prefixes []netip.Prefix) (string, bool) {
	peer, _ := directAuthPeer(request)
	if !peer.IsValid() || !trustedAuthProxy(peer, prefixes) {
		return request.Host, true
	}
	return request.Host, conf.MatchesForwardedHost(request.Host, request.Header.Values("X-Forwarded-Host"))
}
