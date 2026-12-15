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
	f.add = append(f.add, v)
	return len(f.add) != f.fail, nil
}
func (f *fakeNaming) DeregisterInstance(v vo.DeregisterInstanceParam) (bool, error) {
	f.remove = append(f.remove, v)
	return !f.offline, nil
}
func (f *fakeNaming) ServerHealthy() bool                  { return !f.offline }
func (f *fakeNaming) Subscribe(v *vo.SubscribeParam) error { f.sub = v; return nil }
func (f *fakeNaming) Unsubscribe(v *vo.SubscribeParam) error {
	if v == f.sub {
		f.unsub++
	}
	return nil
}
func (f *fakeNaming) GetService(v vo.GetServiceParam) (model.Service, error) {
	f.get = v
	return model.Service{Hosts: f.hosts, LastRefTime: f.ref}, f.readErr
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
		f.readErr = errors.New("read failed")
		f.sub.SubscribeCallback(nil, nil)
		check(true)
		f.readErr = nil
		f.offline = true
		time.Sleep(time.Minute)
		check(true)
		f.offline = false
		// The SDK is reachable but still returns the old cached revision.
		time.Sleep(snapshotLifetime - time.Minute - time.Second)
		check(true)
		time.Sleep(time.Second)
		check(false)
		f.ref++
		f.sub.SubscribeCallback(f.hosts, nil)
		check(true)
		_, release, ok := p.Acquire()
		if !ok {
			t.Fatal("missing client after refresh")
		}
		release(true)
		time.Sleep(4 * time.Second)
		check(false)
		f.ref++
		f.sub.SubscribeCallback(f.hosts, nil)
		check(true)
		f.ref++
		f.hosts = nil
		f.sub.SubscribeCallback(nil, nil)
		check(false)
	})
}
