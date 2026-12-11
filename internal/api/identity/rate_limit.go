package identity

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultAuthIPRatePerMinute    = 60
	defaultAuthIPBurst            = 30
	defaultAuthLoginRatePerMinute = 30
	defaultAuthLoginBurst         = 15
	maxRateLimitBuckets           = 8192
	rateLimitBucketIdleTTL        = 15 * time.Minute
)

// RateLimitConfig controls in-process throttling for public authentication routes.
type RateLimitConfig struct {
	IPPerMinute    float64
	IPBurst        float64
	LoginPerMinute float64
	LoginBurst     float64
}

func defaultRateLimitConfig() RateLimitConfig {
	return RateLimitConfig{
		IPPerMinute:    defaultAuthIPRatePerMinute,
		IPBurst:        defaultAuthIPBurst,
		LoginPerMinute: defaultAuthLoginRatePerMinute,
		LoginBurst:     defaultAuthLoginBurst,
	}
}

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

type keyedRateLimiter struct {
	mu         sync.Mutex
	ratePerSec float64
	burst      float64
	buckets    map[string]tokenBucket
	now        func() time.Time
}

func newKeyedRateLimiter(perMinute, burst float64) *keyedRateLimiter {
	if perMinute <= 0 || burst <= 0 {
		return nil
	}
	return &keyedRateLimiter{
		ratePerSec: perMinute / 60.0,
		burst:      burst,
		buckets:    make(map[string]tokenBucket),
		now:        time.Now,
	}
}

func (l *keyedRateLimiter) allow(key string) bool {
	if l == nil || key == "" {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, exists := l.buckets[key]
	if !exists {
		if len(l.buckets) >= maxRateLimitBuckets {
			l.evictLocked(now)
		}
		bucket = tokenBucket{tokens: l.burst, lastSeen: now}
	} else {
		elapsed := now.Sub(bucket.lastSeen).Seconds()
		if elapsed > 0 {
			bucket.tokens += elapsed * l.ratePerSec
			if bucket.tokens > l.burst {
				bucket.tokens = l.burst
			}
		}
		bucket.lastSeen = now
	}
	if bucket.tokens < 1.0 {
		l.buckets[key] = bucket
		return false
	}
	bucket.tokens -= 1.0
	l.buckets[key] = bucket
	return true
}

func (l *keyedRateLimiter) evictLocked(now time.Time) {
	var oldestKey string
	var oldestTime time.Time
	for k, v := range l.buckets {
		if now.Sub(v.lastSeen) > rateLimitBucketIdleTTL {
			delete(l.buckets, k)
			continue
		}
		if oldestTime.IsZero() || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
		}
	}
	if len(l.buckets) >= maxRateLimitBuckets && oldestKey != "" {
		delete(l.buckets, oldestKey)
	}
}

type authRateLimiter struct {
	byIP    *keyedRateLimiter
	byLogin *keyedRateLimiter
}

func newAuthRateLimiter(cfg RateLimitConfig) *authRateLimiter {
	return &authRateLimiter{
		byIP:    newKeyedRateLimiter(cfg.IPPerMinute, cfg.IPBurst),
		byLogin: newKeyedRateLimiter(cfg.LoginPerMinute, cfg.LoginBurst),
	}
}

func (r *authRateLimiter) allowIP(req *http.Request, trustedProxies []netip.Prefix) bool {
	if r == nil || r.byIP == nil {
		return true
	}
	return r.byIP.allow(clientAddressKey(req, trustedProxies))
}

func (r *authRateLimiter) allowLogin(rawLogin string) bool {
	if r == nil || r.byLogin == nil {
		return true
	}
	key := strings.ToLower(strings.TrimSpace(rawLogin))
	if key == "" {
		return true
	}
	return r.byLogin.allow(key)
}

func clientAddressKey(req *http.Request, trustedProxies []netip.Prefix) string {
	if req == nil {
		return ""
	}
	remote := strings.TrimSpace(req.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		remote = host
	}
	peer, err := netip.ParseAddr(remote)
	if err != nil {
		return remote
	}
	peer = peer.WithZone("").Unmap()
	if !trustedAuthProxy(peer, trustedProxies) {
		return peer.String()
	}

	// Rightmost entries are closest to the server. Stop as soon as we leave
	// the trusted proxy chain and ignore any information from earlier hops.
	for _, line := range slices.Backward(req.Header.Values("X-Forwarded-For")) {
		for _, hop := range slices.Backward(strings.Split(line, ",")) {
			addr, err := netip.ParseAddr(strings.TrimSpace(hop))
			if err != nil || addr.Zone() != "" {
				return peer.String()
			}
			addr = addr.Unmap()
			if !trustedAuthProxy(addr, trustedProxies) {
				return addr.String()
			}
		}
	}
	return peer.String()
}

func trustedAuthProxy(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
