package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type lookupIPFunc func(context.Context, string, string) ([]netip.Addr, error)

func (lookup lookupIPFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return lookup(ctx, network, host)
}

func TestPublicEndpointRechecksDNSAndDialsOnlyCheckedAddresses(t *testing.T) {
	const endpoint = "https://bot.example.test/hook/credential"
	ip := func(value string) netip.Addr { return netip.MustParseAddr(value) }
	answer := []netip.Addr{ip("1.1.1.1"), ip("2606:4700:4700::1111")}
	var lookups int
	resolver := lookupIPFunc(func(_ context.Context, network, host string) ([]netip.Addr, error) {
		lookups++
		if network != "ip" || host != "bot.example.test" {
			t.Errorf("unexpected DNS lookup %s %s", network, host)
		}
		return answer, nil
	})
	if err := validatePublicEndpoint(t.Context(), endpoint, resolver); err != nil {
		t.Fatal(err)
	}
	var connections []string
	client := newClient(resolver, func(_ context.Context, _, address string) (net.Conn, error) {
		connections = append(connections, address)
		return nil, errors.New("offline")
	})
	answer = []netip.Addr{ip("1.1.1.1"), ip("::ffff:10.1.2.3")}
	if _, _, err := client.Send(t.Context(), endpoint, "delivery", nil, []byte("{}")); !errors.Is(err, ErrUnsafeEndpoint) {
		t.Fatalf("changed DNS was accepted: %v", err)
	}
	if len(connections) != 0 || lookups != 2 {
		t.Fatalf("mixed DNS must be rejected before dialing: calls=%v lookups=%d", connections, lookups)
	}
	for _, rejected := range [][]netip.Addr{nil, {ip("127.0.0.1")}, answer} {
		answer = rejected
		if err := validatePublicEndpoint(t.Context(), endpoint, resolver); !errors.Is(err, ErrUnsafeEndpoint) {
			t.Fatalf("unsafe save DNS accepted: %v", err)
		}
	}
	answer = []netip.Addr{ip("1.1.1.1"), ip("2606:4700:4700::1111")}
	if _, _, err := client.Send(t.Context(), endpoint, "delivery", nil, []byte("{}")); err == nil ||
		strings.Contains(err.Error(), "credential") {
		t.Fatalf("unsafe transport error: %v", err)
	}
	if len(connections) != 2 || connections[0] != "1.1.1.1:443" || connections[1] != "[2606:4700:4700::1111]:443" {
		t.Fatalf("request dialed unexpected addresses: %v", connections)
	}
}

func TestFeishuChannelSignsRichTextAndRequiresProviderSuccess(t *testing.T) {
	client := NewClient()
	const endpoint = "https://bot.example.test/hook/credential"
	const itemURL = "https://workspace.example.test/items/record"
	secret := []byte("test secret")
	for _, tc := range []struct {
		name, response string
		status         int
		expected       error
		signed         bool
	}{
		{name: "signed", response: `{"code":0,"msg":"success"}`, status: http.StatusOK, signed: true},
		{name: "unsigned", response: `{"code":0}`, status: http.StatusOK},
		{name: "provider rejected", response: `{"code":19021,"msg":"credential"}`, status: http.StatusOK, expected: ErrProviderRejected},
		{name: "provider throttle", response: `{"code":11232}`, status: http.StatusOK, expected: ErrProviderRateLimited},
		{name: "absent result code", response: `{"StatusCode":0}`, status: http.StatusOK, expected: ErrProviderRejected},
		{name: "malformed", response: `{"code":`, status: http.StatusOK, expected: ErrProviderRejected},
		{name: "redirect", response: ``, status: http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				var message feishuPostMessage
				if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
					t.Fatal(err)
				}
				post := message.Content["post"]["zh_cn"]
				if message.MessageType != "post" || post.Title != "发布提醒" || len(post.Content) != 2 ||
					len(post.Content[0]) != 1 || post.Content[0][0] != (feishuPostElement{Tag: "text", Text: "<at user_id=\"all\">"}) ||
					len(post.Content[1]) != 1 || post.Content[1][0].Tag != "a" || post.Content[1][0].Href != itemURL {
					t.Fatalf("incorrect Feishu message: %+v", post)
				}
				if tc.signed {
					mac := hmac.New(sha256.New, []byte(message.Timestamp+"\n"+string(secret)))
					if message.Timestamp == "" || message.Sign != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
						t.Fatal("invalid Feishu timestamp/signature")
					}
				} else if message.Timestamp != "" || message.Sign != "" {
					t.Fatal("optional Feishu signing data leaked into unsigned message")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.response)),
					Header: http.Header{"Retry-After": {"25"}, "Location": {"https://elsewhere.example.test"}}}, nil
			})
			var signingKey []byte
			if tc.signed {
				signingKey = secret
			}
			status, retry, err := client.SendFeishu(t.Context(), endpoint, signingKey, "发布提醒",
				[]string{`<at user_id="all">`}, itemURL)
			if !errors.Is(err, tc.expected) || status != tc.status || retry != 25*time.Second || calls != 1 {
				t.Fatalf("unexpected send result: status=%d delay=%v calls=%d err=%v", status, retry, calls, err)
			}
		})
	}
}
