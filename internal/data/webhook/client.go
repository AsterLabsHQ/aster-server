package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"

	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/netguard"
)

const Timeout = 8 * time.Second

type Client struct {
	http *http.Client
}

func NewClient() *Client {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return newClient(net.DefaultResolver, dialer.DialContext)
}

func newClient(resolver netguard.Resolver, dial func(context.Context, string, string) (net.Conn, error)) *Client {
	guard := netguard.Dialer{Resolver: resolver, Dial: dial}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || port != "443" || !webhookbiz.ValidHostname(host) {
				return nil, webhookbiz.ErrUnsafeEndpoint
			}
			conn, err := guard.DialContext(ctx, network, address)
			if errors.Is(err, netguard.ErrBlocked) {
				return nil, webhookbiz.ErrUnsafeEndpoint
			}
			return conn, err
		},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  5 * time.Second,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
	}
	return &Client{http: &http.Client{
		Transport: transport, Timeout: Timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// ValidatePublicEndpoint checks the current DNS answers without connecting.
// Delivery independently resolves the host again and dials the verified IP.
func ValidatePublicEndpoint(ctx context.Context, raw string) error {
	return validatePublicEndpoint(ctx, raw, net.DefaultResolver)
}

func validatePublicEndpoint(ctx context.Context, raw string, resolver netguard.Resolver) error {
	if err := webhookbiz.ValidateEndpoint(raw); err != nil {
		return err
	}
	endpoint, _ := url.Parse(raw)
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if _, err := (netguard.Dialer{Resolver: resolver}).Addresses(ctx, endpoint.Hostname()); err != nil {
		return webhookbiz.ErrUnsafeEndpoint
	}
	return nil
}

func (c *Client) post(ctx context.Context, endpoint, id string, secret, payload []byte) (*http.Response, error) {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(payload)
	return c.postJSON(ctx, endpoint, payload, http.Header{
		"Webhook-Id":        {id},
		"Webhook-Timestamp": {timestamp},
		"Webhook-Signature": {"v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))},
	})
}

func (c *Client) postJSON(ctx context.Context, endpoint string, payload []byte, headers http.Header) (*http.Response, error) {
	if err := webhookbiz.ValidateEndpoint(endpoint); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, webhookbiz.ErrUnsafeEndpoint
	}
	if headers != nil {
		request.Header = headers
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err == nil {
		return response, nil
	}
	// Bot URLs can carry credentials in the path. A redirect error may also
	// include a complete URL received from the remote endpoint.
	var networkError net.Error
	switch {
	case errors.Is(err, webhookbiz.ErrUnsafeEndpoint):
		return nil, webhookbiz.ErrUnsafeEndpoint
	case errors.Is(err, context.Canceled):
		return nil, context.Canceled
	case errors.As(err, &networkError) && networkError.Timeout():
		return nil, context.DeadlineExceeded
	default:
		return nil, webhookbiz.ErrRequestFailed
	}
}

func (c *Client) Verify(ctx context.Context, endpoint string, secret []byte) error {
	challenge := uuid.NewString()
	payload, err := json.Marshal(struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}{Type: "subscription.verification", Challenge: challenge})
	if err != nil {
		return err
	}
	response, err := c.post(ctx, endpoint, uuid.NewString(), secret, payload)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return webhookbiz.ErrVerificationFailed
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(body) > 4096 {
		return webhookbiz.ErrVerificationFailed
	}
	var echo struct {
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(body, &echo) != nil || echo.Challenge != challenge {
		return webhookbiz.ErrVerificationFailed
	}
	return nil
}

func (c *Client) Send(ctx context.Context, endpoint, id string, secret, payload []byte) (int, time.Duration, error) {
	response, err := c.post(ctx, endpoint, id, secret, payload)
	if err != nil {
		return 0, 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, retryAfter(response.Header.Get("Retry-After"), time.Now()), nil
}

func retryAfter(value string, now time.Time) time.Duration {
	const limit = 24 * time.Hour
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), int64(limit/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return min(max(date.Sub(now), 0), limit)
	}
	return 0
}
