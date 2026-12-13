package server

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestRuntimeSecretTransport(t *testing.T) {
	const (
		trusted   = "192.0.2.1:9000"
		untrusted = "198.51.100.1:9000"
	)
	for _, test := range []struct {
		name, scheme, peer string
		proto              []string
		plain, want        bool
	}{
		{"direct TLS", "https", untrusted, nil, false, true},
		{"direct cleartext", "http", untrusted, nil, false, false},
		{"spoofed TLS", "http", untrusted, []string{"https"}, false, false},
		{"TLS terminator", "http", trusted, []string{"https"}, false, true},
		{"unknown upstream", "http", trusted, nil, false, false},
		{"ambiguous upstream", "http", trusted, []string{"https", "http"}, false, false},
		{"combined values", "http", trusted, []string{"http, https"}, false, false},
		{"cleartext upstream", "https", trusted, []string{"http"}, false, false},
		{"plain cookies", "http", trusted, []string{"https"}, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := service{secureCookies: !test.plain, trustedAuthProxyCIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}
			req := httptest.NewRequest("POST", test.scheme+"://studio.example.test/open/v1/tenant/agent-runtimes", nil)
			req.RemoteAddr = test.peer
			for _, value := range test.proto {
				req.Header.Add("X-Forwarded-Proto", value)
			}
			if got := s.secureRuntimeTransport(req); got != test.want {
				t.Fatalf("secure runtime transport = %v, want %v", got, test.want)
			}
		})
	}
}
