package server

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

type failingTenantLookup struct {
	identitybiz.TenantLookup
	err error
}

func (f failingTenantLookup) SingleTenant(context.Context) (string, error) { return "", f.err }

type startupLookup struct{ identitybiz.TenantLookup }

func (startupLookup) SingleTenant(ctx context.Context) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		return "", errors.New("unbounded tenant check")
	}
	return "", ctx.Err()
}

func TestBackendTenantCheckUsesStartupContext(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleProject)
	var err error
	cfg.HTTP.TenantAddresses, err = conf.NewTenantAddresses(conf.SingleAddressMode, "", false)
	if err != nil {
		t.Fatal(err)
	}
	state := lifecycle.New(0)
	defer state.Cancel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	cancel()
	_, _, err = NewBackendApp(ctx, cfg, &BackendHTTPServer{Server: kratoshttp.NewServer()}, Config{TenantLookup: startupLookup{}}, slog.Default(), discovery.Discovery{}, state)
	if !errors.Is(err, ErrTenantAddressMode) || !errors.Is(err, context.Canceled) || !lifecycle.OnlyCanceled(err) {
		t.Fatalf("tenant startup cancellation: %v", err)
	}
}

func TestAppChecksSingleTenantBeforeStartingWorkers(t *testing.T) {
	var cfg conf.Config
	cfg.Serve.InlineWorkflowJobs = true
	addresses, err := conf.NewTenantAddresses(conf.SingleAddressMode, "", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTP.TenantAddresses = addresses
	lookup := failingTenantLookup{err: errors.New("ambiguous tenant")}
	app, release, err := NewApp(cfg, kratoshttp.NewServer(), lookup, nil, slog.Default())
	if app != nil || release != nil || !errors.Is(err, lookup.err) || !errors.Is(err, ErrTenantAddressMode) || lifecycle.OnlyCanceled(err) {
		t.Fatalf("expected a tenant check failure before starting workers: %v", err)
	}
}

func TestAppOwnsInlineWorkerShutdown(t *testing.T) {
	for _, tc := range []struct {
		name            string
		inline, stopApp bool
		want            int
	}{
		{"standalone", false, true, 0},
		{"inline", true, true, 1},
		{"startup failure", true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg conf.Config
			cfg.Serve.InlineWorkflowJobs = tc.inline
			addresses, err := conf.NewTenantAddresses(conf.SubdomainAddressMode, "example.test", false)
			if err != nil {
				t.Fatal(err)
			}
			cfg.HTTP.TenantAddresses = addresses
			logtest.PreserveDefault(t)
			logger := slog.New(slog.DiscardHandler)
			starts, stops := 0, 0
			app, cleanup, err := NewApp(cfg, kratoshttp.NewServer(), nil, func(context.Context) func() error {
				starts++
				return func() error { stops++; return nil }
			}, logger)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if log.Default() != logger {
				t.Fatal("Kratos did not receive the injected logger")
			}
			if app.Name() != "ones-api" || starts != tc.want || stops != 0 {
				t.Fatalf("app %q started %d and stopped %d workers", app.Name(), starts, stops)
			}
			if tc.stopApp {
				if err := app.Stop(); err != nil {
					t.Fatal(err)
				}
				if stops != tc.want {
					t.Fatalf("Kratos stop returned before worker shutdown (calls=%d)", stops)
				}
			}
			cleanup()
			cleanup()
			if stops != tc.want {
				t.Fatalf("worker shutdown called %d times, want %d", stops, tc.want)
			}
		})
	}
}

func TestBackendNeverStartsInlineWorkers(t *testing.T) {
	logtest.PreserveDefault(t)
	for _, role := range backendRoles {
		cfg := httpRoleConfig(t, role)
		cfg.Serve.InlineWorkflowJobs = true
		app, cleanup, err := NewApp(cfg, kratoshttp.NewServer(), failingTenantLookup{}, func(context.Context) func() error {
			t.Fatalf("%s started inline workers", role)
			return nil
		}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		if app.Name() != "ones-"+string(role) {
			t.Errorf("unexpected process name %s", app.Name())
		}
	}
}
