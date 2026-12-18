package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
)

func TestConfigureHTTPServerTimeouts(t *testing.T) {
	server := kratoshttp.NewServer(kratoshttp.Address("127.0.0.1:0"), kratoshttp.Timeout(10*time.Second))
	httpbase.ConfigureTimeouts(server, 10*time.Second)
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
	httpbase.ConfigureTimeouts(serverLong, 25*time.Second)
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
		{30 * time.Second, 35 * time.Second},
	}
	for _, tc := range cases {
		if got := GracefulStopTimeout(tc.in); got != tc.want {
			t.Fatalf("GracefulStopTimeout(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestNewHTTPServer(t *testing.T) {
	cfg := conf.HTTPConfig{Addr: "127.0.0.1:0", Timeout: 25 * time.Second}
	var called bool
	srv, err := NewHTTPServer(cfg, Config{
		HealthCheck: func(context.Context) error { called = true; return nil },
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if srv.ReadTimeout != 30*time.Second {
		t.Fatalf("ReadTimeout = %v, want 30s", srv.ReadTimeout)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK || !called {
		t.Fatalf("health status = %d, probe called = %v", w.Code, called)
	}
}

func TestNewHTTPServerRejectsInvalidRegistration(t *testing.T) {
	srv, err := NewHTTPServer(conf.HTTPConfig{}, Config{WebhookSigningKey: []byte("invalid")}, slog.Default())
	if err == nil || srv != nil {
		t.Fatalf("expected registration to fail before serving, got server %v, error %v", srv, err)
	}
}
