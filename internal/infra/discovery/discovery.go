// Package discovery adapts the process registry to Kratos. Clients select a
// logical service and transport, never a provider-specific registration key.
package discovery

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/go-kratos/kratos/v3/registry"
)

const (
	snapshotLifetime = 10 * time.Minute
	failureIsolation = 30 * time.Second
)

// Source is the part of registry.Discovery used by RPC clients.
type Source interface {
	Watch(context.Context, string) (registry.Watcher, error)
}

// Discovery is empty in static mode.
type Discovery struct {
	Registrar registry.Registrar
	HTTP      registry.Discovery
	GRPC      Source
}

// Pool owns a single subscription and one reusable client per endpoint.
// Removing an endpoint immediately stops new calls. Its last caller closes it.
type Pool[T any] struct {
	name    string
	mu      sync.Mutex
	next    int
	live    []*target[T]
	open    func(*url.URL) (T, func(), error)
	expires time.Time
	timer   *time.Timer
	present map[string]*url.URL
	failed  map[string]*time.Timer
	skip    func(T) bool
}

// Option configures a Pool before its subscription starts.
type Option[T any] func(*Pool[T])

// SkipWhen lets Acquire pass over clients that report a local failure state,
// such as a gRPC channel in TransientFailure. If every client matches,
// Acquire still selects one rather than stopping calls.
func SkipWhen[T any](skip func(T) bool) Option[T] {
	return func(p *Pool[T]) { p.skip = skip }
}

type target[T any] struct {
	addr    string
	client  T
	close   func()
	busy    int
	retired bool
}

// Watch keeps the last successful snapshot across read failures. A successful
// empty read, unlike a failed read, immediately retires every endpoint.
func Watch[T any](d Source, name, scheme string, open func(*url.URL) (T, func(), error), opts ...Option[T]) (*Pool[T], func(), error) {
	if d == nil {
		return nil, nil, errors.New("missing discovery provider")
	}
	ctx, cancel := context.WithCancel(context.Background())
	w, err := d.Watch(ctx, name)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	p := &Pool[T]{name: name, open: open}
	for _, opt := range opts {
		opt(p)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer p.close()
		for ctx.Err() == nil {
			items, err := w.Next()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				// Providers own retry timing so new notifications can wake a read.
				log.Warn("discovery read failed", "target_service", name)
				continue
			}
			// Only a full list renews the snapshot deadline.
			delta, ok := w.(interface{ incremental() bool })
			p.update(items, name, scheme, !ok || !delta.incremental())
		}
	}()
	return p, sync.OnceFunc(func() {
		cancel()
		_ = w.Stop()
		<-done
	}), nil
}

func (p *Pool[T]) update(instances []*registry.ServiceInstance, name, scheme string, full bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if full {
		if p.timer != nil {
			p.timer.Stop()
		}
		p.expires = time.Now().Add(snapshotLifetime)
		p.timer = time.AfterFunc(snapshotLifetime, p.expire)
	} else if !time.Now().Before(p.expires) {
		return
	}
	// Count all valid addresses before excluding failures. An address may
	// still be present in another slice after a deletion.
	p.present = make(map[string]*url.URL, len(instances))
	for _, instance := range instances {
		if instance == nil || instance.Name != name {
			continue
		}
		for _, endpoint := range instance.Endpoints {
			u, err := url.Parse(endpoint)
			if err != nil || u.Scheme != scheme || u.Hostname() == "" || u.Port() == "" ||
				u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				continue
			}
			p.present[u.Host] = u
		}
	}
	for addr, timer := range p.failed {
		if full || p.present[addr] == nil {
			timer.Stop()
			delete(p.failed, addr)
		}
	}
	p.rebuild()
}

func (p *Pool[T]) rebuild() {
	old := make(map[string]*target[T], len(p.live))
	for _, t := range p.live {
		old[t.addr] = t
	}
	p.live = nil
	add := func(addr string) {
		t := old[addr]
		if t == nil {
			client, closeClient, err := p.open(p.present[addr])
			if err != nil {
				return
			}
			t = &target[T]{addr: addr, client: client, close: closeClient}
		}
		delete(old, addr)
		p.live = append(p.live, t)
	}
	for addr := range p.present {
		if p.failed[addr] == nil {
			add(addr)
		}
	}
	// A delta can remove the last healthy replica after others were isolated.
	// Only addresses still in the current snapshot retain a failure timer.
	if len(p.live) == 0 && time.Now().Before(p.expires) {
		for addr, timer := range p.failed {
			timer.Stop()
			delete(p.failed, addr)
			add(addr)
		}
	}
	slices.SortFunc(p.live, func(a, b *target[T]) int { return strings.Compare(a.addr, b.addr) })
	for _, t := range old {
		t.retire()
	}
}

func (p *Pool[T]) isolate(addr string) {
	if p.failed == nil {
		p.failed = make(map[string]*time.Timer)
	}
	var timer *time.Timer
	timer = time.AfterFunc(failureIsolation, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		// A full list or a removal may have ended this isolation already.
		if p.failed[addr] != timer || !time.Now().Before(p.expires) {
			return
		}
		delete(p.failed, addr)
		p.rebuild()
	})
	p.failed[addr] = timer
}

func (t *target[T]) retire() {
	t.retired = true
	if t.busy == 0 {
		t.close()
	}
}

func (p *Pool[T]) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.clear()
}

func (p *Pool[T]) expire() {
	p.mu.Lock()
	// close may have won the lock while this timer was firing, and a newer
	// snapshot may have moved the deadline.
	if p.timer == nil || time.Now().Before(p.expires) {
		p.mu.Unlock()
		return
	}
	p.timer = nil
	p.clear()
	p.mu.Unlock()
	// Providers can stop refreshing without returning an error, for example a
	// Nacos cache on a healthy connection. Warn even for an empty snapshot:
	// callers would otherwise never see identity come back.
	log.Warn("discovery snapshot expired", "target_service", p.name)
}

func (p *Pool[T]) clear() {
	for _, timer := range p.failed {
		timer.Stop()
	}
	p.failed = nil
	p.present = nil
	for _, t := range p.live {
		t.retire()
	}
	p.live = nil
}

func (p *Pool[T]) available() bool {
	return len(p.live) != 0 && time.Now().Before(p.expires)
}

// Available checks the current snapshot without advancing the rotation or
// holding a lease. It makes no network calls.
func (p *Pool[T]) Available() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.available()
}

// Acquire selects once. The caller must release after the entire response,
// including any streaming body, reporting transport failures only.
func (p *Pool[T]) Acquire() (T, func(failed bool), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.available() {
		var empty T
		return empty, nil, false
	}
	n := len(p.live)
	start := p.next % n
	t := p.live[start]
	p.next = (start + 1) % n
	if p.skip != nil {
		for i := range n {
			if c := p.live[(start+i)%n]; !p.skip(c.client) {
				t, p.next = c, (start+i+1)%n
				break
			}
		}
	}
	t.busy++
	return t.client, func(failed bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		// A shared outage must not eject the last remaining replica.
		if failed && !t.retired && len(p.live) > 1 {
			p.isolate(t.addr)
			i := slices.Index(p.live, t)
			p.live = slices.Delete(p.live, i, i+1)
			t.retire()
		}
		t.busy--
		if t.retired && t.busy == 0 {
			t.close()
		}
	}, true
}
