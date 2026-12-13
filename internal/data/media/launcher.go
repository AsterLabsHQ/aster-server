// Package media coordinates private, lease-fenced previews of committed files.
package media

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

var (
	errNode    = errors.New("media launcher unavailable")
	errBusy    = errors.New("media node busy")
	errInvalid = errors.New("invalid media output")
	errLimit   = errors.New("media input too large")
)

type Launcher struct {
	endpoint string
	http     *http.Client
}

func NewLauncher(endpoint, ca, cert, key string) (*Launcher, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("expected a media launcher HTTPS origin")
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid media node CA")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}},
		TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: 15 * time.Second, DisableCompression: true}
	return &Launcher{endpoint: u.String(), http: &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type remoteState struct {
	State   string
	Files   []string
	Recipe  string
	Attempt string
}

func (l *Launcher) call(ctx context.Context, t *task, method, name string, src io.ReadCloser, until time.Time) (*http.Response, error) {
	path := l.endpoint + "/v1/attempts/" + t.attempt + "/" + t.recipe
	if name != "" {
		path += "?file=" + url.QueryEscape(name)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, src)
	if err != nil {
		if src != nil {
			src.Close()
		}
		return nil, errNode
	}
	if src != nil {
		req.ContentLength = t.size
	}
	if method == http.MethodPut {
		req.Header.Set("X-Input-SHA256", t.sha)
		req.Header.Set("X-Lease-Until", until.UTC().Format(time.RFC3339Nano))
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return nil, errNode
	}
	switch resp.StatusCode {
	case 200, 202:
		return resp, nil
	case 413:
		err = errLimit
	case 429:
		err = errBusy
	default:
		err = errNode
	}
	resp.Body.Close()
	return nil, err
}

func (l *Launcher) control(ctx context.Context, t *task, method string, src io.ReadCloser, until time.Time) (remoteState, error) {
	var s remoteState
	resp, err := l.call(ctx, t, method, "", src, until)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &s) != nil || s.Attempt != t.attempt || s.Recipe != t.recipe {
		return s, errNode
	}
	return s, nil
}

func (l *Launcher) wait(ctx context.Context, t *task, s remoteState) ([]string, error) {
	for {
		switch s.State {
		case "ready":
			return s.Files, nil
		case "failed":
			return nil, errInvalid
		case "staging", "running":
		default:
			return nil, errNode
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
		var err error
		s, err = l.control(ctx, t, "GET", nil, time.Time{})
		if err != nil {
			return nil, err
		}
	}
}

func (l *Launcher) cancel(ctx context.Context, t *task) {
	stop, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	_, _ = l.control(stop, t, "DELETE", nil, time.Time{})
}
