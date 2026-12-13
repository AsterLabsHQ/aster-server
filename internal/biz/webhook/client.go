package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

var (
	ErrUnsafeEndpoint     = errors.New("webhook endpoint must be public HTTPS")
	ErrVerificationFailed = errors.New("webhook endpoint did not echo the challenge")
	ErrRequestFailed      = errors.New("webhook request failed")
)

func ValidateEndpoint(raw string) error {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\t\r\n\\?#") {
		return ErrUnsafeEndpoint
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" ||
		(parsed.Port() != "" && parsed.Port() != "443") || !ValidHostname(parsed.Hostname()) {
		return ErrUnsafeEndpoint
	}
	return nil
}

func ValidHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if ch != '-' && !(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'z') && !(ch >= 'A' && ch <= 'Z') {
				return false
			}
		}
	}
	return true
}

func DeriveSecret(master []byte, subscriptionID string, seed []byte) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte("ones-webhook-v1\x00" + subscriptionID + "\x00"))
	mac.Write(seed)
	return mac.Sum(nil)
}

func FormatSecret(secret []byte) string { return "whsec_" + base64.StdEncoding.EncodeToString(secret) }
