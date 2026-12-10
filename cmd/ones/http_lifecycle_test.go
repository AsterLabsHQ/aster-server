package main

import (
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestConfigureHTTPServerTimeouts(t *testing.T) {
	server := kratoshttp.NewServer(kratoshttp.Address("127.0.0.1:0"), kratoshttp.Timeout(10*time.Second))
	configureHTTPServerTimeouts(server, 10*time.Second)
	if server.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", server.ReadHeaderTimeout)
	}
	if server.ReadTimeout != 15*time.Second {
		t.Fatalf("ReadTimeout = %v, want 15s", server.ReadTimeout)
	}
	if server.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", server.IdleTimeout)
	}

	// Larger configured request timeouts extend ReadTimeout proportionally.
	serverLong := kratoshttp.NewServer(kratoshttp.Address("127.0.0.1:0"), kratoshttp.Timeout(25*time.Second))
	configureHTTPServerTimeouts(serverLong, 25*time.Second)
	if serverLong.ReadTimeout != 30*time.Second {
		t.Fatalf("ReadTimeout for 25s request timeout = %v, want 30s", serverLong.ReadTimeout)
	}
}

func TestGracefulStopTimeoutBounds(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{0, 15 * time.Second},
		{5 * time.Second, 15 * time.Second},
		{10 * time.Second, 15 * time.Second},
		{12 * time.Second, 17 * time.Second},
		{30 * time.Second, 20 * time.Second},
	}
	for _, tc := range cases {
		if got := gracefulStopTimeout(tc.in); got != tc.want {
			t.Fatalf("gracefulStopTimeout(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
