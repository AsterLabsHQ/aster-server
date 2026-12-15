package discovery

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/go-kratos/kratos/v3/registry"
	"github.com/go-logr/logr"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

var configureKlog sync.Once

type kubernetesConfigError struct{ message, hint string }

func (e kubernetesConfigError) Error() string       { return e.message }
func (e kubernetesConfigError) StartupHint() string { return e.hint }

func newKubernetes(namespace string) (Discovery, func(), error) {
	// klog is process-wide. Only configure it in Kubernetes mode, before
	// starting client-go. The ListWatch below logs sanitized errors via Kratos.
	configureKlog.Do(func() { klog.SetLogger(logr.Discard()) })
	if len(validation.IsDNS1123Label(namespace)) != 0 {
		return Discovery{}, nil, kubernetesConfigError{
			"invalid EndpointSlice namespace",
			"ONES_DISCOVERY_NAMESPACE is required and must be a DNS-1123 label (1-63 lowercase letters, digits or hyphens, starting and ending with a letter or digit).",
		}
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return Discovery{}, nil, kubernetesConfigError{
			"missing Kubernetes in-cluster configuration",
			"Kubernetes in-cluster configuration is required. Check the API service environment and mounted service account token.",
		}
	}
	return kubernetesDiscovery(namespace, cfg)
}

// Keep the process scheme limited to discovery.k8s.io/v1. The generated
// clientset scheme registers all built-in API groups.
func kubernetesDiscovery(namespace string, cfg *rest.Config) (Discovery, func(), error) {
	scheme := runtime.NewScheme()
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		return Discovery{}, nil, err
	}
	cfg.APIPath = "/apis"
	cfg.GroupVersion = &discoveryv1.SchemeGroupVersion
	cfg.NegotiatedSerializer = serializer.NewCodecFactory(scheme).WithoutConversion()
	client, err := rest.RESTClientFor(cfg)
	if err != nil {
		return Discovery{}, nil, errors.New("cannot initialize EndpointSlice client")
	}
	lw := cache.NewFilteredListWatchFromClient(client, "endpointslices", namespace, func(o *metav1.ListOptions) {
		o.LabelSelector = discoveryv1.LabelServiceName + "=" + string(conf.RoleIdentity)
		// A periodic full list must confirm the latest state, even after expiry.
		if !o.Watch && o.ResourceVersion == "0" {
			o.ResourceVersion = ""
		}
	})
	return Discovery{GRPC: sliceSource{namespace, lw}}, func() {
		utilnet.CloseIdleConnectionsFor(client.Client.Transport)
	}, nil
}

type sliceSource struct {
	namespace string
	listWatch *cache.ListWatch
}

// Keep LIST separate from WATCH so only a complete Replace renews the lease.
type sliceListWatch struct {
	*cache.ListWatch
	service string
	// A successful LIST does not mean WATCH has recovered. A successful
	// handshake alone does not mean the stream is delivering events either.
	listFailure, watchFailure, streamFailure atomic.Int32
	listed                                   atomic.Bool
}

func (*sliceListWatch) IsWatchListSemanticsUnSupported() bool { return true }

// Zero means healthy and positive values are API status codes.
const (
	unknownFailure int32 = -1
	watchClosed    int32 = -2
)

func (lw *sliceListWatch) report(ctx context.Context, last *atomic.Int32, err error) {
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		last.Store(0)
		return
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) && status.Status().Code > 0 {
		code := status.Status().Code
		if last.Swap(code) != code {
			log.Warn("EndpointSlice watch failed", "target_service", lw.service, "status", code)
		}
	} else if last.Swap(unknownFailure) != unknownFailure {
		log.Warn("EndpointSlice watch failed", "target_service", lw.service, "reason", "unknown")
	}
}

func (lw *sliceListWatch) ListWithContext(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
	items, err := lw.ListWatch.ListWithContext(ctx, opts)
	if err == nil {
		// Mark success before report clears listFailure, so the end-of-cycle
		// check always sees at least one of the two.
		lw.listed.Store(true)
	}
	lw.report(ctx, &lw.listFailure, err)
	return items, err
}

func (lw *sliceListWatch) WatchWithContext(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	stream, err := lw.ListWatch.WatchWithContext(ctx, opts)
	lw.report(ctx, &lw.watchFailure, err)
	if err != nil {
		return nil, err
	}
	events := make(chan watch.Event)
	proxy := watch.NewProxyWatcher(events)
	go func() {
		defer close(events)
		defer stream.Stop()
		received := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-proxy.StopChan():
				return
			case event, ok := <-stream.ResultChan():
				if !ok {
					// Stop and upstream closure may be ready simultaneously.
					if !received && ctx.Err() == nil && !proxy.Stopping() &&
						lw.streamFailure.Swap(watchClosed) != watchClosed {
						log.Warn("EndpointSlice watch failed", "target_service", lw.service, "reason", "watch_closed")
					}
					return
				}
				received = true
				var eventErr error
				if event.Type == watch.Error {
					eventErr = apierrors.FromObject(event.Object)
				}
				lw.report(ctx, &lw.streamFailure, eventErr)
				select {
				case events <- event:
				case <-ctx.Done():
					return
				case <-proxy.StopChan():
					return
				}
			}
		}
	}()
	return proxy, nil
}

func (s sliceSource) Watch(ctx context.Context, name string) (registry.Watcher, error) {
	if name != conf.RoleIdentity.ServiceName() {
		return nil, errors.New("unknown RPC service")
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &sliceWatcher{ctx: ctx, cancel: cancel, updates: make(chan sliceSnapshot), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for ctx.Err() == nil {
			// Resync replays a local cache. Bound the reflector lifetime instead
			// so a quiet or stalled watch also gets a fresh, authoritative LIST.
			cycle, stop := context.WithTimeout(ctx, 3*time.Minute+rand.N(time.Minute))
			// Scope deduplication to one cycle so a persistent failure still
			// warns once every 3–4 minutes, even without a recovery event.
			lw := &sliceListWatch{ListWatch: s.listWatch, service: name}
			store := &sliceStore{ctx: cycle, namespace: s.namespace, updates: w.updates}
			cache.NewReflector(lw, &discoveryv1.EndpointSlice{}, store, 0).RunWithContext(cycle)
			stop()
			// client-go waits out throttling (Retry-After) inside one LIST, so a
			// cycle can end before any failure reaches report.
			if ctx.Err() == nil && lw.listFailure.Load() == 0 && !lw.listed.Load() {
				log.Warn("EndpointSlice watch failed", "target_service", name, "reason", "no_list")
			}
		}
	}()
	return w, nil
}

type sliceSnapshot struct {
	items []*registry.ServiceInstance
	delta bool
}

type sliceWatcher struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	updates chan sliceSnapshot
	delta   bool
}

func (w *sliceWatcher) Next() ([]*registry.ServiceInstance, error) {
	select {
	case <-w.ctx.Done():
		return nil, w.ctx.Err()
	case snap := <-w.updates:
		w.delta = snap.delta
		return snap.items, nil
	}
}

func (w *sliceWatcher) incremental() bool { return w.delta }

func (w *sliceWatcher) Stop() error {
	w.cancel()
	<-w.done
	return nil
}

// Reflector serializes mutations. Keep one entry per slice so deleting a
// duplicate never withdraws an address still advertised by another slice.
type sliceStore struct {
	ctx       context.Context
	namespace string
	updates   chan<- sliceSnapshot
	slices    map[string]*discoveryv1.EndpointSlice
}

func (s *sliceStore) Replace(objects []any, _ string) error {
	s.slices = make(map[string]*discoveryv1.EndpointSlice, len(objects))
	for _, obj := range objects {
		slice := obj.(*discoveryv1.EndpointSlice)
		s.slices[slice.Name] = slice
	}
	return s.publish(false)
}

func (s *sliceStore) Add(obj any) error {
	slice := obj.(*discoveryv1.EndpointSlice)
	s.slices[slice.Name] = slice
	return s.publish(true)
}

func (s *sliceStore) Update(obj any) error { return s.Add(obj) }
func (s *sliceStore) Delete(obj any) error {
	delete(s.slices, obj.(*discoveryv1.EndpointSlice).Name)
	return s.publish(true)
}
func (*sliceStore) Resync() error { return nil }

func (s *sliceStore) publish(delta bool) error {
	addrs := make(map[netip.AddrPort]bool)
	for _, slice := range s.slices {
		if slice.Namespace != s.namespace || slice.Labels[discoveryv1.LabelServiceName] != string(conf.RoleIdentity) {
			continue
		}
		collectRPCAddresses(slice, addrs)
	}
	items := make([]*registry.ServiceInstance, 0, len(addrs))
	for addr := range addrs {
		items = append(items, &registry.ServiceInstance{ID: addr.String(), Name: conf.RoleIdentity.ServiceName(), Endpoints: []string{"grpcs://" + addr.String()}})
	}
	select {
	case s.updates <- sliceSnapshot{items, delta}:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func collectRPCAddresses(slice *discoveryv1.EndpointSlice, addrs map[netip.AddrPort]bool) {
	for _, port := range slice.Ports {
		if port.Name == nil || *port.Name != "grpcs" || port.Protocol != nil && *port.Protocol != "TCP" ||
			port.Port == nil || *port.Port < 1 || *port.Port > 65535 {
			continue
		}
		for _, ep := range slice.Endpoints {
			c := ep.Conditions
			if c.Ready == nil || !*c.Ready || c.Terminating != nil && *c.Terminating {
				continue
			}
			for _, raw := range ep.Addresses {
				ip, err := netip.ParseAddr(raw)
				if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" || ip.Is4In6() {
					continue
				}
				if ip.Is4() && slice.AddressType == discoveryv1.AddressTypeIPv4 || ip.Is6() && slice.AddressType == discoveryv1.AddressTypeIPv6 {
					addrs[netip.AddrPortFrom(ip, uint16(*port.Port))] = true
				}
			}
		}
	}
}
