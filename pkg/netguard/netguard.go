// Package netguard connects to addresses that customers configure without
// reaching the private network of the deployment.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// ErrBlocked reports a host that has no address or an address that is not allowed.
var ErrBlocked = errors.New("address is not allowed")

type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Dialer connects only to public addresses and to the listed private networks.
type Dialer struct {
	Resolver Resolver
	Dial     func(ctx context.Context, network, address string) (net.Conn, error)
	Private  []netip.Prefix
}

// Addresses resolves a host. One address that is not allowed rejects all of them.
func (d Dialer) Addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	addresses, err := d.Resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addresses) == 0 || len(addresses) > 32 {
		return nil, ErrBlocked
	}
	for _, address := range addresses {
		if !d.allows(address.Unmap()) {
			return nil, ErrBlocked
		}
	}
	return addresses, nil
}

// DialContext connects to a checked address, so a second DNS answer cannot
// replace it. TLS still authenticates the original host.
func (d Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrBlocked
	}
	addresses, err := d.Addresses(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range addresses {
		var conn net.Conn
		conn, err = d.Dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func (d Dialer) allows(ip netip.Addr) bool {
	for _, prefix := range d.Private {
		if prefix.Contains(ip) {
			return true
		}
	}
	return public(ip)
}

var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")

func public(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !publicIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range nonPublicRanges {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
