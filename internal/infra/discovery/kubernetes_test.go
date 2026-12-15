package discovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/go-kratos/kratos/v3/registry"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

// Timer callbacks log from their own goroutines, so guard the buffer.
type warningBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *warningBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *warningBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *warningBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func (b *warningBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func captureSliceWarnings(t *testing.T) *warningBuffer {
	logtest.PreserveDefault(t)
	logs := &warningBuffer{}
	log.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	return logs
}

func TestKubernetesListWatchScope(t *testing.T) {
	requests := make(chan string, 8)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/apis/discovery.k8s.io/v1/namespaces/aster/endpointslices" ||
			q.Get("labelSelector") != "kubernetes.io/service-name=identity" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		kind := "LIST"
		if q.Get("watch") == "true" {
			kind = "WATCH"
		}
		request := strings.TrimSpace(kind + " " + q.Get("resourceVersion"))
		select {
		case requests <- request:
		case <-r.Context().Done():
			return
		}
		switch request {
		case "LIST":
			if q.Has("resourceVersion") {
				t.Errorf("list permits stale data: %s", r.URL)
			}
			_, _ = io.WriteString(w, `{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSliceList","metadata":{"resourceVersion":"42"},"items":[]}`)
		case "WATCH 42":
			_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSlice","metadata":{"resourceVersion":"43"}}}`+"\n")
		case "WATCH 43":
			_, _ = io.WriteString(w, `{"type":"ERROR","object":{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Expired","message":"history unavailable","code":410}}`+"\n")
		case "LIST 43":
			_, _ = io.WriteString(w, `{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSliceList","metadata":{"resourceVersion":"44"},"items":[]}`)
		case "WATCH 44":
			<-r.Context().Done()
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}))
	defer api.Close()
	d, stop, err := kubernetesDiscovery("aster", &rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lw := d.GRPC.(sliceSource).listWatch
	// Verify the actual wire type. A decoding failure can also trigger a relist.
	stream, err := lw.WatchWithContext(ctx, metav1.ListOptions{ResourceVersion: "43"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Stop()
	event := <-stream.ResultChan()
	status, ok := event.Object.(*metav1.Status)
	if event.Type != watch.Error || !ok || status.Code != 410 || status.Reason != metav1.StatusReasonExpired {
		t.Fatalf("watch error: %+v", event)
	}
	logs := captureSliceWarnings(t)
	w, err := d.GRPC.Watch(ctx, "aster.identity")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = w.Stop()
		checkSliceWarning(t, logs.String(), `"status":410`)
	}()
	for range 2 {
		if _, err := w.Next(); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"WATCH 43", "LIST", "WATCH 42", "WATCH 43", "LIST 43", "WATCH 44"} {
		select {
		case got := <-requests:
			if got != want {
				t.Fatalf("request = %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("missing %s", want)
		}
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
	mu      sync.Mutex
	items   []discoveryv1.EndpointSlice
	offline bool
	lists   int
	stream  *watch.RaceFreeFakeWatcher
}

func (f *fakeSlices) setState(offline bool, items ...discoveryv1.EndpointSlice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline, f.items = offline, items
}

func (f *fakeSlices) currentStream() *watch.RaceFreeFakeWatcher {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stream
}

func (f *fakeSlices) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

func (f *fakeSlices) source(t *testing.T) sliceSource {
	// apimachinery's global error throttle captures wall time at init and
	// would sleep for decades under synctest. These serial tests keep only
	// the SDK's log handler, leaving the Reflector's retry backoff intact.
	handlers := utilruntime.ErrorHandlers
	utilruntime.ErrorHandlers = handlers[:1]
	t.Cleanup(func() { utilruntime.ErrorHandlers = handlers })

	return sliceSource{"aster", &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.lists++
			if f.offline {
				return nil, apierrors.NewServiceUnavailable("list unavailable")
			}
			return &discoveryv1.EndpointSliceList{ListMeta: metav1.ListMeta{ResourceVersion: "42"}, Items: slices.Clone(f.items)}, nil
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.offline {
				return nil, apierrors.NewServiceUnavailable("watch unavailable")
			}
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
		stream := f.currentStream()
		stream.Delete(&a)
		checkPool(t, p, "10.0.0.1:9101", "[fd00::1]:9101")
		first, release, ok := p.Acquire()
		if !ok || first != "10.0.0.1:9101" {
			t.Fatal("expected first replica")
		}
		stream.Delete(&b)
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
		stream.Modify(modified)
		checkPool(t, p)
		stream.Add(&a)
		checkPool(t, p, "10.0.0.1:9101")
		f.setState(false)
		stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})
		time.Sleep(3 * time.Second)
		checkPool(t, p)
		if f.listCount() < 2 {
			t.Fatal("410 did not trigger a full list")
		}
	})
}

func TestEndpointSliceFailureIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := rpcSlice("a", "10.0.0.1"), rpcSlice("b", "10.0.0.1")
		spare := rpcSlice("spare", "10.0.0.2")
		f := &fakeSlices{items: []discoveryv1.EndpointSlice{a, b, spare}}
		p, stop, err := Watch(f.source(t), "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		_, release, ok := p.Acquire()
		if !ok {
			t.Fatal("missing replica")
		}
		release(true)
		checkPool(t, p, "10.0.0.2:9101")
		stream := f.currentStream()
		stream.Delete(&a)
		checkPool(t, p, "10.0.0.2:9101") // b still advertises the failed address.
		other := rpcSlice("other", "10.0.0.2")
		stream.Add(&other)
		checkPool(t, p, "10.0.0.2:9101")
		down := b.DeepCopy()
		down.Endpoints[0].Conditions.Ready = new(false)
		stream.Modify(down)
		checkPool(t, p, "10.0.0.2:9101")
		stream.Modify(&b)
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
	})
}

func TestEndpointSliceDisconnectAndRelist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSlices{items: []discoveryv1.EndpointSlice{rpcSlice("a", "10.0.0.1")}}
		p, stop, err := Watch(f.source(t), "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		checkPool(t, p, "10.0.0.1:9101")
		time.Sleep(time.Minute)
		b := rpcSlice("b", "10.0.0.2")
		stream := f.currentStream()
		stream.Add(&b)
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		f.setState(true)
		stream.Stop()
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		time.Sleep(snapshotLifetime - time.Minute - 10*time.Second)
		checkPool(t, p, "10.0.0.1:9101", "10.0.0.2:9101")
		if f.listCount() < 2 {
			t.Fatal("no relist attempted while disconnected")
		}
		_, release, ok := p.Acquire()
		if !ok {
			t.Fatal("no replica")
		}
		release(true)
		checkPool(t, p, "10.0.0.2:9101")
		time.Sleep(9 * time.Second)
		checkPool(t, p, "10.0.0.2:9101")
		time.Sleep(time.Second)
		checkPool(t, p)
		// A late delta from a stalled stream cannot revive the expired list.
		p.update([]*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://10.0.0.9:9101"}}}, "aster.identity", "grpcs", false)
		checkPool(t, p)
		f.setState(false, rpcSlice("new", "10.0.0.3"))
		time.Sleep(2 * time.Minute)
		checkPool(t, p, "10.0.0.3:9101")
		time.Sleep(2 * snapshotLifetime)
		checkPool(t, p, "10.0.0.3:9101")
	})
}

func TestKubernetesWatchRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		f := &fakeSlices{}
		src := f.source(t)
		src.listWatch.WatchFuncWithContext = func(ctx context.Context, _ metav1.ListOptions) (watch.Interface, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		_, stop, err := Watch(src, "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if f.listCount() != 2 || logs.Len() != 0 {
			t.Fatalf("rotation: %d lists, logs %s", f.listCount(), logs)
		}
		stop()
		synctest.Wait()
		if logs.Len() != 0 {
			t.Fatalf("shutdown: %s", logs)
		}
	})
}

func checkSliceWarning(t *testing.T, got, field string) {
	t.Helper()
	if strings.Count(got, `"level":"WARN"`) != 1 || !strings.Contains(got, `"target_service":"aster.identity"`) ||
		!strings.Contains(got, field) || strings.Contains(got, "unavailable") {
		t.Fatalf("expected one sanitized warning for %s, got %s", field, got)
	}
}

func TestKubernetesEmptyWatchStreams(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("resourceVersion") == "43" {
			_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"apiVersion":"discovery.k8s.io/v1","kind":"EndpointSlice","metadata":{"resourceVersion":"44"}}}`+"\n")
		}
	}))
	defer api.Close()
	d, stop, err := kubernetesDiscovery("aster", &rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	logs := captureSliceWarnings(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lw := &sliceListWatch{ListWatch: d.GRPC.(sliceSource).listWatch, service: "aster.identity"}
	read := func(version string, want ...watch.EventType) {
		t.Helper()
		stream, err := lw.WatchWithContext(ctx, metav1.ListOptions{ResourceVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Stop()
		var got []watch.EventType
		for event := range stream.ResultChan() {
			got = append(got, event.Type)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("watch events = %v, want %v", got, want)
		}
	}
	read("42")
	read("42")
	checkSliceWarning(t, logs.String(), `"reason":"watch_closed"`)
	logs.Reset()
	read("43", watch.Bookmark)
	if logs.Len() != 0 {
		t.Fatalf("nonempty stream: %s", logs)
	}
	read("44")
	checkSliceWarning(t, logs.String(), `"reason":"watch_closed"`)
}

func TestKubernetesWatchWarnings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		f := &fakeSlices{}
		f.setState(true)
		src := f.source(t)
		lw := &sliceListWatch{ListWatch: src.listWatch, service: "aster.identity"}
		ctx := t.Context()
		opts := metav1.ListOptions{ResourceVersion: "42", AllowWatchBookmarks: true}
		check := func(field string) {
			t.Helper()
			synctest.Wait()
			checkSliceWarning(t, logs.String(), field)
			logs.Reset()
		}
		for range 2 {
			if _, err := lw.ListWithContext(ctx, opts); !apierrors.IsServiceUnavailable(err) {
				t.Fatalf("LIST: %v", err)
			}
		}
		check(`"status":503`)
		for range 2 {
			if _, err := lw.WatchWithContext(ctx, opts); !apierrors.IsServiceUnavailable(err) {
				t.Fatalf("WATCH: %v", err)
			}
		}
		check(`"status":503`)
		f.setState(false)
		stopped, err := lw.WatchWithContext(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		stopped.Stop()
		f.currentStream().Stop()
		<-stopped.ResultChan()
		child, cancel := context.WithCancel(ctx)
		canceled, err := lw.WatchWithContext(child, opts)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		f.currentStream().Stop()
		<-canceled.ResultChan()
		if logs.Len() != 0 {
			t.Fatalf("active stop or cancellation warned: %s", logs)
		}
		for i := range 3 {
			stream, err := lw.WatchWithContext(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Stop()
			if i == 2 {
				check(`"status":410`)
				// Only a successful event resets consecutive stream errors.
				item := rpcSlice("a", "10.0.0.1")
				f.currentStream().Add(&item)
				if got := <-stream.ResultChan(); got.Type != watch.Added || got.Object != &item {
					t.Fatalf("changed event: %+v", got)
				}
			}
			status := &metav1.Status{Code: 410, Message: "unavailable"}
			f.currentStream().Error(status)
			if got := <-stream.ResultChan(); got.Type != watch.Error || got.Object != status {
				t.Fatalf("changed error: %+v", got)
			}
			stream.Stop()
			<-stream.ResultChan()
		}
		check(`"status":410`)
		f.setState(true)
		_, _ = lw.WatchWithContext(ctx, opts)
		check(`"status":503`)
	})
}

func TestKubernetesWatchBackoffReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		f := &fakeSlices{offline: true}
		_, stop, err := Watch(f.source(t), "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if f.listCount() < 3 {
			t.Fatal("expected repeated LIST failures")
		}
		checkSliceWarning(t, logs.String(), `"status":503`)
		f.setState(false)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		stream := f.currentStream()
		if stream == nil {
			t.Fatal("watch did not recover")
		}
		time.Sleep(125 * time.Second)
		stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if f.currentStream() == stream {
			t.Fatal("backoff did not reset after two healthy minutes")
		}
	})
}

func TestKubernetesWarningRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		src := (&fakeSlices{}).source(t)
		src.listWatch.ListWithContextFunc = func(context.Context, metav1.ListOptions) (runtime.Object, error) {
			return nil, errors.New("network unavailable")
		}
		_, stop, err := Watch(src, "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		// Five minutes crosses exactly one 3–4 minute rotation boundary.
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		stop()
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected one warning per cycle, got %s", logs)
		}
		for _, line := range lines {
			checkSliceWarning(t, line, `"reason":"unknown"`)
		}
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
		_, _, err := New(cfg)
		e, ok := err.(interface{ StartupHint() string })
		if !ok || !strings.Contains(e.StartupHint(), "ONES_DISCOVERY_NAMESPACE is required") ||
			!strings.Contains(e.StartupHint(), "DNS-1123 label") || ns != "" && strings.Contains(e.StartupHint(), ns) {
			t.Fatalf("scope %q: %v", ns, err)
		}
	}
	t.Setenv("ONES_DISCOVERY_NAMESPACE", "aster")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	_, _, err = New(cfg)
	if e, ok := err.(interface{ StartupHint() string }); !ok || !strings.Contains(e.StartupHint(), "in-cluster configuration is required") {
		t.Fatalf("missing in-cluster hint: %v", err)
	}
}

func TestKubernetesThrottledCycleWarns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		src := (&fakeSlices{}).source(t)
		// client-go waits out Retry-After inside one LIST until the cycle ends.
		src.listWatch.ListWithContextFunc = func(ctx context.Context, _ metav1.ListOptions) (runtime.Object, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		_, stop, err := Watch(src, "aster.identity", "grpcs", openAddress)
		if err != nil {
			t.Fatal(err)
		}
		// Five minutes crosses exactly one 3–4 minute rotation boundary. The
		// cycle cancelled by stop stays silent.
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		stop()
		checkSliceWarning(t, strings.TrimSpace(logs.String()), `"reason":"no_list"`)
	})
}

func TestPoolSnapshotExpiryWarns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureSliceWarnings(t)
		p := &Pool[string]{name: "aster.identity", open: openAddress}
		defer p.close()
		p.update([]*registry.ServiceInstance{{Name: "aster.identity", Endpoints: []string{"grpcs://10.0.0.1:9101"}}}, "aster.identity", "grpcs", true)
		checkPool(t, p, "10.0.0.1:9101")
		time.Sleep(snapshotLifetime - time.Second)
		checkPool(t, p, "10.0.0.1:9101")
		if logs.Len() != 0 {
			t.Fatalf("warned before expiry: %s", logs)
		}
		time.Sleep(time.Second)
		checkPool(t, p)
		checkSliceWarning(t, strings.TrimSpace(logs.String()), `"msg":"discovery snapshot expired"`)
	})
}
