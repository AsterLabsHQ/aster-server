package process

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

func adminAddress() (string, error) {
	raw := strings.TrimSpace(os.Getenv("ONES_ADMIN_ADDR"))
	if raw == "" {
		return "127.0.0.1:18080", nil
	}
	addr, err := netip.ParseAddrPort(raw)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 || addr.Addr().Zone() != "" {
		return "", errors.New("ONES_ADMIN_ADDR requires a loopback IP and port")
	}
	return addr.String(), nil
}

func drainWait(worker bool) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv("ONES_DRAIN_WAIT"))
	if raw == "" {
		if worker {
			return 0, nil
		}
		return 10 * time.Second, nil
	}
	wait, err := time.ParseDuration(raw)
	if err != nil || wait < 0 {
		return 0, errors.New("ONES_DRAIN_WAIT requires a non-negative duration")
	}
	return wait, nil
}

func startAdmin(listener net.Listener, state *lifecycle.State) func(context.Context) error {
	closing := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz/live", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /healthz/startup", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-state.Started():
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /healthz/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if !state.Ready(ctx) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-state.Drain():
			w.WriteHeader(http.StatusOK)
		case <-closing:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(listener)
	}()
	return func(ctx context.Context) error {
		// Startup can fail before the propagation window ends. Release drain
		// waiters while still waiting for readiness checks to leave Wire resources.
		close(closing)
		err := srv.Shutdown(ctx)
		if err != nil {
			// Close can succeed while a readiness check is still using Wire resources.
			err = errors.Join(err, srv.Close())
		}
		// Initialization can fail before Serve has registered its listener.
		// In that case Serve itself closes it on observing Shutdown.
		<-done
		return err
	}
}

func adminCommand(ctx context.Context, address string, args []string) error {
	method, path, timeout := http.MethodGet, "", 3*time.Second
	switch {
	case len(args) == 2 && args[0] == "probe" && (args[1] == "startup" || args[1] == "live" || args[1] == "ready"):
		path = "/healthz/" + args[1]
	case len(args) == 1 && args[0] == "drain":
		wait, err := drainWait(false)
		if err != nil {
			return err
		}
		timeout += wait
		method, path = http.MethodPost, "/drain"
	default:
		return errors.New("expected probe startup|live|ready or drain")
	}
	client := http.Client{
		Timeout: timeout, Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+address+path, nil)
	if err != nil {
		return err
	}
	req.Close = true
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("management request failed")
	}
	return nil
}
