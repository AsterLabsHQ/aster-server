package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

type answers []netip.Addr

func (a answers) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) { return a, nil }

func TestDialerAllowsPublicAndListedAddresses(t *testing.T) {
	private := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")}
	for input, want := range map[string]bool{
		"1.1.1.1": true, "2606:4700:4700::1111": true, "10.1.2.3": true, "::ffff:10.1.2.3": true,
		"10.2.0.1": false, "127.0.0.1": false, "169.254.169.254": false, "100.64.0.1": false, "192.0.2.1": false,
		"::1": false, "fc00::1": false, "::ffff:10.2.0.1": false, "2001:db8::1": false,
	} {
		var dialed string
		dialer := Dialer{Resolver: answers{netip.MustParseAddr(input)}, Private: private,
			Dial: func(_ context.Context, _, address string) (net.Conn, error) {
				dialed = address
				return nil, errors.New("offline")
			}}
		_, err := dialer.DialContext(t.Context(), "tcp", "sso.example.test:8443")
		if got := !errors.Is(err, ErrBlocked); got != want || (dialed != "") != want {
			t.Errorf("%s: allowed=%v dialed=%q, want allowed=%v", input, got, dialed, want)
		}
	}
	mixed := Dialer{Resolver: answers{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("127.0.0.1")}}
	for _, resolver := range []Resolver{mixed.Resolver, answers(nil)} {
		if _, err := (Dialer{Resolver: resolver}).Addresses(t.Context(), "sso.example.test"); !errors.Is(err, ErrBlocked) {
			t.Errorf("answers %v were accepted: %v", resolver, err)
		}
	}
}
