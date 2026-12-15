package discovery

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func TestKubernetesListWatchScope(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/apis/discovery.k8s.io/v1/namespaces/aster/endpointslices" ||
			q.Get("labelSelector") != "kubernetes.io/service-name=identity" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		if q.Get("watch") == "true" {
			if q.Get("resourceVersion") != "42" {
				t.Errorf("watch resource version: %s", r.URL)
			}
			_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSlice","metadata":{"resourceVersion":"43"}}}`+"\n")
			return
		}
		if q.Has("resourceVersion") {
			t.Errorf("list permits stale data: %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSliceList","metadata":{"resourceVersion":"42"},"items":[]}`)
	}))
	defer api.Close()
	d, stop, err := kubernetesDiscovery("aster", &rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	lw := d.GRPC.(sliceSource).listWatch
	obj, err := lw.ListWithContext(t.Context(), metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := lw.WatchWithContext(t.Context(), metav1.ListOptions{ResourceVersion: obj.(*discoveryv1.EndpointSliceList).ResourceVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Stop()
	if event := <-stream.ResultChan(); event.Type != watch.Bookmark {
		t.Fatalf("watch event: %v", event)
	}
}

func rpcSlice(name, addr string) discoveryv1.EndpointSlice {
	return discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Namespace: "aster", Name: name, Labels: map[string]string{discoveryv1.LabelServiceName: "identity"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: new("grpcs"), Port: new(int32(9101)), Protocol: new(corev1.ProtocolTCP)}},
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{addr}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}}},
	}
}

type fakeSlices struct {
	items   []discoveryv1.EndpointSlice
	offline bool
	lists   int
	stream  *watch.RaceFreeFakeWatcher
}

func (f *fakeSlices) source(t *testing.T) sliceSource {
	return sliceSource{"aster", &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			f.lists++
			if f.offline {
				return nil, apierrors.NewResourceExpired("list unavailable")
			}
			return &discoveryv1.EndpointSliceList{ListMeta: metav1.ListMeta{ResourceVersion: "42"}, Items: f.items}, nil
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			if opts.ResourceVersion != "42" || !opts.AllowWatchBookmarks {
				t.Errorf("unexpected watch options: %+v", opts)
			}
			f.stream = watch.NewRaceFreeFake()
			return f.stream, nil
		},
	}}
}

func checkPool(t *testing.T, p *Pool[string], want ...string) {
	t.Helper()
	synctest.Wait()
	p.mu.Lock()
	var got []string
	for _, target := range p.live {
		got = append(got, target.client)
	}
	p.mu.Unlock()
	if !slices.Equal(got, want) || p.Available() != (len(want) > 0) {
		t.Fatalf("pool = %v, want %v", got, want)
	}
	if len(want) == 0 {
		if _, _, ok := p.Acquire(); ok {
			t.Fatal("acquired a retired client")
		}
	}
}

func TestEndpointSlicePool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := rpcSlice("a", "10.0.0.1")
		a.Ports = append(a.Ports,
			discoveryv1.EndpointPort{Name: new("http"), Port: new(int32(8101))},
			discoveryv1.EndpointPort{Name: new("grpcs"), Port: new(int32(9000)), Protocol: new(corev1.ProtocolUDP)},
			discoveryv1.EndpointPort{Name: new("grpcs"), Port: new(int32(65536))})
		a.Endpoints = append(a.Endpoints,
			discoveryv1.Endpoint{Addresses: []string{"10.0.0.3"}},
			discoveryv1.Endpoint{Addresses: []string{"10.0.0.4"}, Conditions: discoveryv1.EndpointConditions{Ready: new(false)}},
			discoveryv1.Endpoint{Addresses: []string{"10.0.0.5"}, Conditions: discoveryv1.EndpointConditions{Ready: new(true), Terminating: new(true)}},
			discoveryv1.Endpoint{Addresses: []string{"::1", "fd00::2", "0.0.0.0", "bad"}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}})
		b := rpcSlice("b", "10.0.0.1")
		b.Endpoints[0].Conditions.Terminating = new(false)
		v6 := rpcSlice("c", "fd00::1")
		v6.AddressType = discoveryv1.AddressTypeIPv6
		other := rpcSlice("other", "10.0.0.9")
		other.Labels[discoveryv1.LabelServiceName] = "project"
		foreign := rpcSlice("foreign", "10.0.0.10")
		foreign.Namespace = "different"
		f := &fakeSlices{items: []discoveryv1.EndpointSlice{a, b, v6, other, foreign}}
		var closed []string
		p, stop, err := Watch(f.source(t), "aster.identity", "grpcs", func(u *url.URL) (string, func(), error) {
			return u.Host, func() { closed = append(closed, u.Host) }, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		checkPool(t, p, "10.0.0.1:9101", "[fd00::1]:9101")
		f.stream.Delete(&a)
		checkPool(t, p, "10.0.0.1:9101", "[fd00::1]:9101")
		first, release, ok := p.Acquire()
		if !ok || first != "10.0.0.1:9101" {
			t.Fatal("expected first replica")
		}
		f.stream.Delete(&b)
		checkPool(t, p, "[fd00::1]:9101")
		if len(closed) != 0 {
			t.Fatal("closed a busy client")
		}
		release(false)
		if !slices.Equal(closed, []string{first}) {
			t.Fatal("retired client was not closed")
		}
		modified := v6.DeepCopy()
		modified.Endpoints[0].Conditions.Terminating = new(true)
		f.stream.Modify(modified)
		checkPool(t, p)
		f.stream.Add(&a)
		checkPool(t, p, "10.0.0.1:9101")
		f.items = nil
		f.stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})
		time.Sleep(3 * time.Second)
		checkPool(t, p)
		if f.lists < 2 {
			t.Fatal("410 did not trigger a full list")
		}
	})
}

func TestEndpointSliceDisconnectAndRelist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSlices{items: []discoveryv1.EndpointSlice{rpcSlice("a", "10.0.0.1"), rpcSlice("b", "10.0.0.2")}}
		p, stop, err := Watch(f.source(t), "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		_, release, ok := p.Acquire()
		if !ok {
			t.Fatal("no replica")
		}
		release(true)
		checkPool(t, p, "10.0.0.2:9101")
		f.stream.Modify(&f.items[1])
		checkPool(t, p, "10.0.0.2:9101")
		f.offline = true
		f.stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})
		time.Sleep(snapshotLifetime - time.Second)
		checkPool(t, p, "10.0.0.2:9101")
		time.Sleep(time.Second)
		checkPool(t, p)
		f.offline = false
		f.items = []discoveryv1.EndpointSlice{rpcSlice("new", "10.0.0.3")}
		time.Sleep(2 * time.Minute)
		checkPool(t, p, "10.0.0.3:9101")
		time.Sleep(2 * snapshotLifetime)
		checkPool(t, p, "10.0.0.3:9101")
	})
}

func TestKubernetesScope(t *testing.T) {
	cfg := conf.Config{Role: conf.RoleIdentity, Discovery: conf.DiscoveryConfig{Mode: conf.DiscoveryK8s}}
	d, stop, err := New(cfg)
	if err != nil || d.Registrar != nil || d.GRPC != nil {
		t.Fatalf("identity started a discovery client: %v", err)
	}
	stop()
	cfg.Role = conf.RoleProject
	for _, ns := range []string{"", "bad/namespace", "UPPER"} {
		t.Setenv("ONES_DISCOVERY_NAMESPACE", ns)
		if _, _, err := New(cfg); err == nil || err.Error() != "invalid EndpointSlice namespace" {
			t.Fatalf("scope %q: %v", ns, err)
		}
	}
}
