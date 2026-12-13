package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestWebhookEndpointPolicy(t *testing.T) {
	for _, input := range []string{
		"http://public.example.com/events", "https://localhost/events", "https://127.0.0.1/events",
		"https://[::1]/events", "https://public.example.com:8443/events", "https://user@public.example.com/events",
		"https://public.example.com/events?secret=value", "https://public.example.com/events#fragment",
	} {
		if !errors.Is(webhookbiz.ValidateEndpoint(input), webhookbiz.ErrUnsafeEndpoint) {
			t.Errorf("endpoint was accepted: %s", input)
		}
	}
	if err := webhookbiz.ValidateEndpoint("https://public.example.com:443/events"); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "100.64.0.1", "192.0.2.1", "::1", "fc00::1", "::ffff:10.1.2.3", "2001:db8::1"} {
		if publicIP(netip.MustParseAddr(input).Unmap()) {
			t.Errorf("address was accepted: %s", input)
		}
	}
	if !publicIP(netip.MustParseAddr("1.1.1.1")) || !publicIP(netip.MustParseAddr("2606:4700:4700::1111")) {
		t.Fatal("valid public address was rejected")
	}
}

func TestWebhookVerificationSignsRawBodyAndDoesNotRedirect(t *testing.T) {
	client := NewClient()
	secret := webhookbiz.DeriveSecret(bytes.Repeat([]byte{1}, 32), "sub", bytes.Repeat([]byte{2}, 32))
	client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		id, unixTime := request.Header.Get("Webhook-Id"), request.Header.Get("Webhook-Timestamp")
		mac := hmac.New(sha256.New, secret)
		mac.Write(append([]byte(id+"."+unixTime+"."), body...))
		if id == "" || unixTime == "" || request.Header.Get("Webhook-Signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Fatal("missing Standard Webhooks signature over the exact transmitted body")
		}
		var payload map[string]string
		if err := json.Unmarshal(body, &payload); err != nil || payload["type"] != "subscription.verification" || payload["challenge"] == "" {
			t.Fatalf("unexpected challenge: %s", body)
		}
		response, _ := json.Marshal(map[string]string{"challenge": payload["challenge"]})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(response))}, nil
	})
	if err := client.Verify(t.Context(), "https://public.example.com/events", secret); err != nil {
		t.Fatal(err)
	}
	var calls int
	client.http.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Body: io.NopCloser(strings.NewReader("")),
			Header: http.Header{"Location": []string{"https://redirect.example.com/events"}}}, nil
	})
	if err := client.Verify(t.Context(), "https://public.example.com/events", secret); !errors.Is(err, webhookbiz.ErrVerificationFailed) || calls != 1 {
		t.Fatalf("verification followed redirect: %d %v", calls, err)
	}
}

func TestWebhookRetryAfterIsBounded(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if retryAfter("300", now) != 5*time.Minute || retryAfter("9999999999", now) != 24*time.Hour ||
		retryAfter("-5", now) != 0 || retryAfter(now.Add(time.Hour).Format(http.TimeFormat), now) != time.Hour {
		t.Fatal("unexpected Retry-After calculation")
	}
}

func TestWebhookReceiverDeduplicatesLostResponse(t *testing.T) {
	const endpoint = "https://receiver.example.test/events"
	const deliveryID = "a4d0275c-760d-55bb-8974-0135d33c9218"
	body := []byte(`{"event_id":"one-outbox-event","type":"work_item.created"}`)
	secret := webhookbiz.DeriveSecret(bytes.Repeat([]byte{1}, 32), "subscription", bytes.Repeat([]byte{2}, 32))
	var mu sync.Mutex
	var requests, effects int
	seen := map[string]bool{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, timestamp := r.Header.Get("Webhook-Id"), r.Header.Get("Webhook-Timestamp")
		raw, err := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(id + "." + timestamp + "."))
		mac.Write(raw)
		if err != nil || !bytes.Equal(raw, body) || id != deliveryID || timestamp == "" ||
			r.Header.Get("Webhook-Signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid signed webhook")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		requests++
		if !seen[id] {
			seen[id] = true
			effects++
		}
		if requests == 1 {
			panic(http.ErrAbortHandler) // Drop the connection after commit, before any response.
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient()
	// Route only this test's signed requests to the local TLS receiver.
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		local := r.Clone(r.Context())
		local.URL.Host = server.Listener.Addr().String()
		return server.Client().Transport.RoundTrip(local)
	})
	status, _, err := client.Send(t.Context(), endpoint, deliveryID, secret, body)
	if status != 0 || !errors.Is(err, webhookbiz.ErrRequestFailed) {
		t.Fatalf("expected a lost response, got status=%d err=%v", status, err)
	}
	status, _, err = client.Send(t.Context(), endpoint, deliveryID, secret, body)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || status != http.StatusNoContent || requests != 2 || effects != 1 {
		t.Fatalf("duplicate delivery: status=%d err=%v requests=%d effects=%d", status, err, requests, effects)
	}
}

func TestWebhookDeliverySignsTheBodyAndStableIDOnRetry(t *testing.T) {
	client := NewClient()
	const endpoint = "https://receiver.example.test/events"
	const deliveryID = "a4d0275c-760d-55bb-8974-0135d33c9218"
	body := []byte(`{"event_id":"event-from-outbox","type":"work_item.created"}`)
	secret := webhookbiz.DeriveSecret(bytes.Repeat([]byte{1}, 32), "subscription", bytes.Repeat([]byte{2}, 32))
	for _, attempt := range []struct {
		status     int
		retryAfter string
		wantDelay  time.Duration
	}{
		{status: http.StatusServiceUnavailable, retryAfter: "120", wantDelay: 2 * time.Minute},
		{status: http.StatusNoContent},
	} {
		client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(request.Body)
			if err != nil || !bytes.Equal(raw, body) {
				t.Fatalf("incorrect delivery payload: %v", err)
			}
			id := request.Header.Get("Webhook-Id")
			timestamp := request.Header.Get("Webhook-Timestamp")
			unixTime, err := strconv.ParseInt(timestamp, 10, 64)
			if err != nil || unixTime <= 0 || id != deliveryID || request.Method != http.MethodPost || request.URL.String() != endpoint {
				t.Fatal("incorrect webhook endpoint, method, identity or timestamp")
			}
			mac := hmac.New(sha256.New, secret)
			mac.Write([]byte(deliveryID + "." + timestamp + "."))
			mac.Write(raw)
			if got := request.Header.Get("Webhook-Signature"); got != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
				t.Fatal("signature does not match the request ID, timestamp and body")
			}
			return &http.Response{StatusCode: attempt.status, Body: http.NoBody,
				Header: http.Header{"Retry-After": []string{attempt.retryAfter}}}, nil
		})
		status, delay, err := client.Send(t.Context(), endpoint, deliveryID, secret, body)
		if err != nil || status != attempt.status || delay != attempt.wantDelay {
			t.Fatalf("unexpected delivery response status=%d delay=%v err=%v", status, delay, err)
		}
	}
}
