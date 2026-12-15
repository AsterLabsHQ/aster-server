package discovery

import (
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3/registry"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

type fakeNaming struct {
	naming_client.INamingClient
	mu      sync.Mutex
	add     []vo.RegisterInstanceParam
	remove  []vo.DeregisterInstanceParam
	fail    int
	sub     *vo.SubscribeParam
	hosts   []model.Instance
	get     vo.GetServiceParam
	unsub   int
	offline bool
	ref     uint64
	readErr error
}

func (f *fakeNaming) RegisterInstance(v vo.RegisterInstanceParam) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add = append(f.add, v)
	return len(f.add) != f.fail, nil
}
func (f *fakeNaming) DeregisterInstance(v vo.DeregisterInstanceParam) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remove = append(f.remove, v)
	return !f.offline, nil
}
func (f *fakeNaming) ServerHealthy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.offline
}
func (f *fakeNaming) Subscribe(v *vo.SubscribeParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sub = v
	return nil
}
func (f *fakeNaming) Unsubscribe(v *vo.SubscribeParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v == f.sub {
		f.unsub++
	}
	return nil
}
func (f *fakeNaming) GetService(v vo.GetServiceParam) (model.Service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.get = v
	return model.Service{Hosts: f.hosts, LastRefTime: f.ref}, f.readErr
}

func (f *fakeNaming) notify(hosts []model.Instance, err error) {
	f.mu.Lock()
	f.readErr = err
	if err == nil {
		f.hosts = hosts
		f.ref++
	}
	callback := f.sub.SubscribeCallback
	f.mu.Unlock()
	callback(hosts, nil)
}

func (f *fakeNaming) notifyError(err error) {
	f.mu.Lock()
	callback := f.sub.SubscribeCallback
	f.mu.Unlock()
	callback(nil, err)
}

func (f *fakeNaming) setOffline(offline bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline = offline
	f.readErr = nil
}

func TestRegistryProtocolAndLifecycle(t *testing.T) {
	for _, fail := range []int{0, 2} {
		f := &fakeNaming{fail: fail}
		p := &provider{client: f, group: "G", cluster: "C"}
		s := &registry.ServiceInstance{Name: "aster.identity", ID: "instance-1", Endpoints: []string{"http://10.1.1.1:8101", "grpcs://10.1.1.1:9101"}}
		err := p.Register(t.Context(), s)
		if (err != nil) != (fail > 0) {
			t.Fatalf("register: %v", err)
		}
		if fail == 0 {
			if err := p.Deregister(t.Context(), s); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.add) != 2 || len(f.remove) != 2 {
			t.Fatal("partial registration leaked")
		}
		for i, scheme := range []string{"http", "grpcs"} {
			a, b := f.add[i], f.remove[i]
			if a.ServiceName != "aster.identity."+scheme || a.Metadata["kind"] != scheme || a.Metadata["id"] != s.ID ||
				!a.Ephemeral || !b.Ephemeral || a.GroupName != "G" || b.GroupName != "G" || b.Cluster != "C" ||
				a.ClusterName != "C" || a.ServiceName != b.ServiceName || a.Ip != b.Ip || a.Port != b.Port {
				t.Fatalf("registration mismatch: %+v %+v", a, b)
			}
		}
	}
}

func TestRegistryOfflineDoesNotAbortShutdown(t *testing.T) {
	f := &fakeNaming{offline: true}
	p := &provider{client: f, group: "G", cluster: "C"}
	s := &registry.ServiceInstance{Name: "aster.identity", ID: "instance-1", Endpoints: []string{"http://10.1.1.1:8101", "grpcs://10.1.1.1:9101"}}
	if err := p.Deregister(t.Context(), s); err != nil || len(f.remove) != 2 {
		t.Fatalf("deregistration interrupted shutdown: %v", err)
	}
}

func TestWatcherFiltersAndPublishesZero(t *testing.T) {
	f := &fakeNaming{}
	p := &provider{client: f, group: "G", cluster: "C"}
	l := lookup{p, "http"}
	w, err := l.Watch(t.Context(), "aster.project")
	if err != nil {
		t.Fatal(err)
	}
	if f.sub.ServiceName != "aster.project.http" || f.sub.GroupName != "G" || f.sub.Clusters[0] != "C" {
		t.Fatal("incorrect subscription")
	}
	valid := model.Instance{Ip: "10.0.0.2", Port: 8102, Healthy: true, Enable: true, Weight: 1, ClusterName: "C", Metadata: map[string]string{"kind": "http", "id": "1"}}
	f.hosts = []model.Instance{valid, valid, valid, valid, valid, valid, valid, valid}
	f.hosts[0].Healthy = false
	f.hosts[1].Enable = false
	f.hosts[2].Weight = 0
	f.hosts[3].Metadata = map[string]string{"kind": "grpcs", "id": "2"}
	f.hosts[4].ClusterName = "other"
	f.hosts[5].Ip = "0.0.0.0"
	f.hosts[6].Port = 65536
	check := func(n int) {
		t.Helper()
		f.ref++
		items, err := w.Next()
		if err != nil || len(items) != n || f.get.ServiceName != f.sub.ServiceName || f.get.GroupName != "G" || f.get.Clusters[0] != "C" {
			t.Fatalf("instances: %v, %v", items, err)
		}
		if n == 1 && (items[0].Name != "aster.project" || items[0].Endpoints[0] != "http://10.0.0.2:8102") {
			t.Fatalf("bad instance: %+v", items[0])
		}
	}
	check(1)
	f.hosts = f.hosts[:7]
	f.sub.SubscribeCallback(f.hosts, nil)
	check(0)
	f.hosts = nil
	f.sub.SubscribeCallback(nil, nil)
	check(0)
	f.hosts = []model.Instance{valid}
	f.sub.SubscribeCallback(f.hosts, nil)
	check(1)
	f.offline = true
	f.sub.SubscribeCallback(f.hosts, nil)
	if _, err := w.Next(); err == nil {
		t.Fatal("offline cache reported an empty snapshot")
	}
	f.offline = false
	f.sub.SubscribeCallback(f.hosts, nil)
	check(1)
	_ = w.Stop()
	_ = w.Stop()
	if _, err := w.Next(); err == nil || f.unsub != 1 {
		t.Fatal("watcher did not stop once")
	}
}

func TestPoolRetiresAfterLastRelease(t *testing.T) {
	var opened, closed atomic.Int64
	p := &Pool[string]{open: func(u *url.URL) (string, func(), error) { opened.Add(1); return u.Host, func() { closed.Add(1) }, nil }}
	defer p.close()
	const name = "aster.project"
	a := &registry.ServiceInstance{Name: name, Endpoints: []string{"http://127.0.0.1:1", "grpcs://127.0.0.1:3"}}
	b := &registry.ServiceInstance{Name: name, Endpoints: []string{"http://127.0.0.1:2"}}
	p.update([]*registry.ServiceInstance{a, b, b}, name, "http", true)
	x, release, _ := p.Acquire()
	y, finish, _ := p.Acquire()
	if x == y || opened.Load() != 2 {
		t.Fatal("missing round robin or duplicate connection")
	}
	finish(false)
	p.update([]*registry.ServiceInstance{b}, name, "http", true)
	if closed.Load() != 0 {
		t.Fatal("interrupted streaming client")
	}
	release(false)
	if closed.Load() != 1 {
		t.Fatal("retired connection leaked")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				if _, done, ok := p.Acquire(); ok {
					done(false)
				}
			}
		})
	}
	for range 50 {
		p.update(nil, name, "http", true)
		if _, _, ok := p.Acquire(); ok {
			t.Fatal("stale endpoint")
		}
		p.update([]*registry.ServiceInstance{a, b}, name, "http", true)
	}
	wg.Wait()
	p.update(nil, name, "http", true)
	if opened.Load() != closed.Load() {
		t.Fatal("leaked connections")
	}
}

func TestDiscoveryScopeRequired(t *testing.T) {
	t.Setenv("ONES_DISCOVERY_ADDR", "localhost:8848")
	t.Setenv("ONES_DISCOVERY_USERNAME", "user")
	t.Setenv("ONES_DISCOVERY_PASSWORD", "not-logged")
	for _, ns := range []string{"", "public", "bad/namespace"} {
		t.Setenv("ONES_DISCOVERY_NAMESPACE", ns)
		if _, _, err := New(conf.Config{Discovery: conf.DiscoveryConfig{Mode: conf.DiscoveryDynamic}}); err == nil {
			t.Fatal("unsafe scope accepted")
		}
	}
	if d, stop, err := New(conf.Config{}); err != nil || d.Registrar != nil {
		t.Fatal("static mode started a registry")
	} else {
		stop()
	}
}

func openAddress(u *url.URL) (string, func(), error) {
	return u.Host, func() {}, nil
}

func TestPoolKeepsLastTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "aster.identity"
		const addr = "10.0.0.1:9101"
		p := &Pool[string]{open: openAddress}
		defer p.close()
		p.update([]*registry.ServiceInstance{{Name: name, Endpoints: []string{"grpcs://" + addr}}}, name, "grpcs", true)
		for _, failed := range []bool{true, false} {
			got, release, ok := p.Acquire()
			if !ok || got != addr {
				t.Fatalf("expected immediate access to the only replica, got %q", got)
			}
			release(failed)
		}
		checkPool(t, p, addr)
	})
}

func TestPoolKeepsTargetsAfterDelta(t *testing.T) {
	const name = "aster.identity"
	const a, b, c = "10.0.0.1:9101", "10.0.0.2:9101", "10.0.0.3:9101"
	items := []*registry.ServiceInstance{
		{Name: name, Endpoints: []string{"grpcs://" + a}},
		{Name: name, Endpoints: []string{"grpcs://" + b}},
		{Name: name, Endpoints: []string{"grpcs://" + c}},
	}
	for _, tc := range []struct {
		name        string
		replicas    []string
		removeFirst bool
		want        []string
	}{
		{"isolate then remove", []string{a, b}, false, []string{a}},
		{"remove then fail", []string{a, b}, true, []string{a}},
		{"two isolated", []string{a, b, c}, false, []string{a, b}},
		{"empty snapshot", []string{a, b}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &Pool[string]{open: openAddress}
				defer p.close()
				n := len(tc.replicas)
				p.update(items[:n], name, "grpcs", true)
				var releases []func(bool)
				for _, want := range tc.replicas[:n-1] {
					got, release, ok := p.Acquire()
					if !ok || got != want {
						t.Fatalf("acquired %q, want %q", got, want)
					}
					releases = append(releases, release)
				}
				if tc.removeFirst {
					p.update(items[:len(tc.want)], name, "grpcs", false)
				}
				for _, release := range releases {
					release(true)
				}
				if !tc.removeFirst {
					checkPool(t, p, tc.replicas[n-1])
					p.update(items[:len(tc.want)], name, "grpcs", false)
				}
				checkPool(t, p, tc.want...)
				// A later delta must not reapply the old isolation.
				p.update(items[:n], name, "grpcs", false)
				checkPool(t, p, tc.replicas...)
			})
		})
	}
}

func TestPoolIsolationWithInFlightRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "aster.identity"
		items := []*registry.ServiceInstance{
			{Name: name, Endpoints: []string{"grpcs://10.0.0.1:9101"}},
			{Name: name, Endpoints: []string{"grpcs://10.0.0.2:9101"}},
		}
		type client struct {
			addr   string
			closed int
		}
		p := &Pool[*client]{open: func(u *url.URL) (*client, func(), error) {
			c := &client{addr: u.Host}
			return c, func() { c.closed++ }, nil
		}}
		defer p.close()
		acquire := func() (*client, func(bool)) {
			t.Helper()
			c, release, ok := p.Acquire()
			if !ok || c.closed != 0 {
				t.Fatal("no usable client")
			}
			return c, release
		}
		p.update(items, name, "grpcs", true)
		old, fail := acquire()
		healthy, finish := acquire()
		finish(false)
		inFlight, late := acquire()
		if inFlight != old || healthy == old {
			t.Fatal("expected two leases on the first replica")
		}
		fail(true)
		for _, failed := range []bool{true, false} {
			c, release := acquire()
			if c != healthy {
				t.Fatal("isolated replica still serving")
			}
			release(failed)
		}
		p.update(items, name, "grpcs", true)
		fresh, release := acquire()
		if fresh == old || fresh.addr != old.addr || old.closed != 0 {
			t.Fatal("full list did not reopen the replica while draining the old client")
		}
		late(true)
		if old.closed != 1 {
			t.Fatalf("old client closed %d times after its last release", old.closed)
		}
		release(false)
		for _, want := range []*client{healthy, fresh} {
			c, done := acquire()
			if c != want {
				t.Fatal("late failure disrupted the new rotation")
			}
			done(false)
		}
		p.update(nil, name, "grpcs", true)
		if old.closed != 1 || fresh.closed != 1 || healthy.closed != 1 {
			t.Fatalf("close counts: old=%d fresh=%d healthy=%d", old.closed, fresh.closed, healthy.closed)
		}
	})
}

func TestPoolIsolationDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "aster.identity"
		const addr = "10.0.0.1:9101"
		const other = "10.0.0.2:9101"
		items := []*registry.ServiceInstance{
			{Name: name, Endpoints: []string{"grpcs://" + addr}},
			{Name: name, Endpoints: []string{"grpcs://" + other}},
		}
		p := &Pool[string]{open: openAddress}
		defer p.close()
		fail := func() {
			t.Helper()
			checkPool(t, p, addr, other)
			for range 2 {
				got, release, ok := p.Acquire()
				if !ok {
					t.Fatal("missing replica")
				}
				release(got == addr)
				if got == addr {
					break
				}
			}
			checkPool(t, p, other)
		}
		p.update(items, name, "grpcs", true)
		fail()
		// Invalid entries with the same host cannot keep an isolation alive.
		p.update([]*registry.ServiceInstance{
			{Name: "aster.other", Endpoints: []string{"grpcs://" + addr}},
			{Name: name, Endpoints: []string{"http://" + addr, "grpcs://" + addr + "/path"}},
		}, name, "grpcs", false)
		p.update(items, name, "grpcs", false)
		fail()
		time.Sleep(10 * time.Second)
		p.update(items, name, "grpcs", true)
		fail()
		time.Sleep(29 * time.Second)
		checkPool(t, p, other) // The first timer must not shorten a later isolation.
		time.Sleep(time.Second)
		checkPool(t, p, addr, other)
		time.Sleep(snapshotLifetime - 31*time.Second)
		fail()
		time.Sleep(30 * time.Second)
		checkPool(t, p) // Snapshot expired one second after failure.
	})
}

func TestNacosNotificationInterruptsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNaming{}
		d := lookup{&provider{client: f, group: "G", cluster: "C"}, "grpcs"}
		p, stop, err := Watch(d, "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		checkPool(t, p)
		f.notify(nil, errors.New("read failed"))
		synctest.Wait()
		f.notify([]model.Instance{{Ip: "10.0.0.1", Port: 9101, Enable: true, Healthy: true, Weight: 1,
			ClusterName: "C", Metadata: map[string]string{"id": "1", "kind": "grpcs"}}}, nil)
		checkPool(t, p, "10.0.0.1:9101")
		f.notify(nil, errors.New("read failed"))
		checkPool(t, p, "10.0.0.1:9101")
		f.notify(nil, nil)
		checkPool(t, p)
	})
}

func TestNacosSubscriptionError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNaming{}
		d := lookup{&provider{client: f, group: "G", cluster: "C"}, "grpcs"}
		w, err := d.Watch(t.Context(), "aster.identity")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Stop()
		f.notifyError(errors.New("subscription failed"))
		if _, err := w.Next(); err == nil || f.get.ServiceName != "" {
			t.Fatalf("expected subscription error before GetService, got service %q, error %v", f.get.ServiceName, err)
		}
		start := time.Now()
		f.notify([]model.Instance{{Ip: "10.0.0.1", Port: 9101, Enable: true, Healthy: true, Weight: 1,
			ClusterName: "C", Metadata: map[string]string{"id": "1", "kind": "grpcs"}}}, nil)
		items, err := w.Next()
		if err != nil || len(items) != 1 || len(items[0].Endpoints) != 1 ||
			items[0].Endpoints[0] != "grpcs://10.0.0.1:9101" || time.Since(start) != 0 {
			t.Fatalf("subscription did not recover immediately: %v, %v", items, err)
		}
	})
}

func TestNacosRetryLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := lookup{&provider{client: &fakeNaming{offline: true}, group: "G", cluster: "C"}, "grpcs"}
		w, err := d.Watch(t.Context(), "aster.identity")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Stop()
		for i, seconds := range []time.Duration{0, 2, 4, 8, 15, 15, 15, 15} {
			start := time.Now()
			if _, err := w.Next(); err == nil {
				t.Fatal("offline watch succeeded")
			}
			delay := time.Since(start)
			limit := seconds * time.Second
			if i == 0 && delay != 0 || i > 0 && (delay < limit/2 || delay >= limit) {
				t.Fatalf("retry %d took %s with limit %s", i, delay, limit)
			}
		}
	})
}

func TestNacosSnapshotLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := model.Instance{Ip: "10.0.0.1", Port: 9101, Enable: true, Healthy: true, Weight: 1, ClusterName: "C",
			Metadata: map[string]string{"id": "1", "kind": "grpcs"}}
		f := &fakeNaming{hosts: []model.Instance{host}}
		d := lookup{&provider{client: f, group: "G", cluster: "C"}, "grpcs"}
		p, stop, err := Watch(d, "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		check := func(want bool) {
			t.Helper()
			synctest.Wait()
			if p.Available() != want {
				t.Fatalf("available = %v, want %v", !want, want)
			}
		}
		check(true)
		f.notify(nil, errors.New("read failed"))
		check(true)
		f.setOffline(true)
		time.Sleep(time.Minute)
		check(true)
		f.setOffline(false)
		// The SDK is reachable but still returns the old cached revision.
		time.Sleep(snapshotLifetime - time.Minute - time.Second)
		check(true)
		time.Sleep(time.Second)
		check(false)
		second := host
		second.Ip = "10.0.0.2"
		second.Metadata = map[string]string{"id": "2", "kind": "grpcs"}
		f.notify([]model.Instance{host, second}, nil)
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		_, release, ok := p.Acquire()
		if !ok {
			t.Fatal("missing client after refresh")
		}
		release(true)
		time.Sleep(4 * time.Second)
		checkPool(t, p, "10.0.0.2:9101")
		f.notify([]model.Instance{host, second}, nil)
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		f.notify(nil, nil)
		check(false)
	})
}

func TestAcquireSkipsUnusableClients(t *testing.T) {
	const name = "aster.identity"
	addrs := []string{"10.0.0.1:9101", "10.0.0.2:9101", "10.0.0.3:9101"}
	var items []*registry.ServiceInstance
	for _, addr := range addrs {
		items = append(items, &registry.ServiceInstance{Name: name, Endpoints: []string{"grpcs://" + addr}})
	}
	failing := map[string]bool{addrs[0]: true, addrs[2]: true}
	p := &Pool[string]{open: openAddress}
	SkipWhen(func(addr string) bool { return failing[addr] })(p)
	defer p.close()
	p.update(items, name, "grpcs", true)
	pick := func() string {
		t.Helper()
		got, release, ok := p.Acquire()
		if !ok {
			t.Fatal("missing replica")
		}
		release(false)
		return got
	}
	for range 4 {
		if got := pick(); got != addrs[1] {
			t.Fatalf("selected %s while a usable replica remained", got)
		}
	}
	// With every client failing, calls still go out in turn.
	failing[addrs[1]] = true
	seen := map[string]bool{}
	for range 3 {
		seen[pick()] = true
	}
	if len(seen) != 3 {
		t.Fatalf("fallback rotation reached %v", seen)
	}
}
