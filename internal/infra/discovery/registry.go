package discovery

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/go-kratos/kratos/v3/registry"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/nacos_client"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/common/http_agent"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

type provider struct {
	client         naming_client.INamingClient
	group, cluster string
}

type lookup struct {
	*provider
	scheme string
}

var label = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// New owns one naming client per process. Nothing (including disk snapshots)
// is shared between environments. Never return raw SDK errors containing credentials.
func New(cfg conf.Config) (Discovery, func(), error) {
	switch cfg.Discovery.Mode {
	case conf.DiscoveryK8s:
		if cfg.Role != conf.RoleIdentity {
			return newKubernetes(os.Getenv("ONES_DISCOVERY_NAMESPACE"))
		}
		return Discovery{}, func() {}, nil
	case "", conf.DiscoveryStatic:
		return Discovery{}, func() {}, nil
	case conf.DiscoveryDynamic:
	default:
		return Discovery{}, nil, errors.New("invalid discovery mode")
	}
	host, rawPort, err := net.SplitHostPort(os.Getenv("ONES_DISCOVERY_ADDR"))
	port, parseErr := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || parseErr != nil || port == 0 || port > 65535-constant.RpcPortOffset || !validHost(host) {
		return Discovery{}, nil, errors.New("invalid discovery address")
	}
	namespace := os.Getenv("ONES_DISCOVERY_NAMESPACE")
	group, cluster := os.Getenv("ONES_DISCOVERY_GROUP"), os.Getenv("ONES_DISCOVERY_CLUSTER")
	if group == "" {
		group = "ASTER"
	}
	if cluster == "" {
		cluster = "DEFAULT"
	}
	user, password := os.Getenv("ONES_DISCOVERY_USERNAME"), os.Getenv("ONES_DISCOVERY_PASSWORD")
	if !label.MatchString(namespace) || namespace == "public" || !label.MatchString(group) || !label.MatchString(cluster) || user == "" || password == "" {
		return Discovery{}, nil, errors.New("missing or invalid discovery scope or credentials")
	}
	dir, err := os.MkdirTemp("", "aster-discovery-")
	if err != nil {
		return Discovery{}, nil, err
	}
	client, err := newNamingClient(host, port, constant.ClientConfig{
		NamespaceId: namespace, Username: user, Password: password, TimeoutMs: 2500,
		NotLoadCacheAtStart: true, UpdateCacheWhenEmpty: true, AsyncUpdateService: true,
		LogLevel: "error", LogDir: dir, CacheDir: dir,
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return Discovery{}, nil, errors.New("discovery client initialization failed")
	}
	p := &provider{client: client, group: group, cluster: cluster}
	return Discovery{Registrar: p, HTTP: lookup{p, "http"}, GRPC: lookup{p, "grpcs"}}, sync.OnceFunc(func() {
		client.CloseClient()
		_ = os.RemoveAll(dir)
	}), nil
}

// Construct the naming client directly. The general SDK factory imports
// configuration-center clients and plugins even for a naming-only process.
func newNamingClient(host string, port uint64, cfg constant.ClientConfig) (*naming_client.NamingClient, error) {
	c := &nacos_client.NacosClient{}
	if err := c.SetClientConfig(cfg); err != nil {
		return nil, err
	}
	server := constant.NewServerConfig(host, port, constant.WithGrpcPort(port+constant.RpcPortOffset))
	if err := c.SetServerConfig([]constant.ServerConfig{*server}); err != nil {
		return nil, err
	}
	if err := c.SetHttpAgent(&http_agent.HttpAgent{}); err != nil {
		return nil, err
	}
	return naming_client.NewNamingClient(c)
}

func validHost(host string) bool {
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func validIP(ip netip.Addr) bool {
	return ip.Zone() == "" && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

// Match the Kratos convention on both sides. The stock watcher subscribes
// verbatim and passes through disabled and unhealthy hosts from GetService.
func key(name, scheme string) string { return name + "." + scheme }

func (p *provider) Register(ctx context.Context, s *registry.ServiceInstance) (result error) {
	if len(s.Endpoints) == 0 || s.ID == "" || s.Name == "" {
		return errors.New("missing service identity or endpoints")
	}
	// Even a failed request may be in the SDK reconnect queue.
	partial := *s
	partial.Endpoints = nil
	defer func() {
		if result != nil {
			_ = p.Deregister(context.WithoutCancel(ctx), &partial)
		}
	}()
	for i, endpoint := range s.Endpoints {
		u, err := url.Parse(endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "grpcs") {
			return errors.New("invalid discovery endpoint")
		}
		addr, err := netip.ParseAddrPort(u.Host)
		if err != nil || !validIP(addr.Addr()) || addr.Port() == 0 {
			return errors.New("advertise a reachable service IP and port")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		partial.Endpoints = s.Endpoints[:i+1]
		ok, err := p.client.RegisterInstance(vo.RegisterInstanceParam{
			ServiceName: key(s.Name, u.Scheme), Ip: addr.Addr().String(), Port: uint64(addr.Port()),
			GroupName: p.group, ClusterName: p.cluster, Weight: 1, Enable: true, Healthy: true, Ephemeral: true,
			Metadata: map[string]string{"kind": u.Scheme, "id": s.ID},
		})
		if err != nil || !ok {
			return errors.New("service registration failed")
		}
	}
	return nil
}

func (p *provider) Deregister(ctx context.Context, s *registry.ServiceInstance) error {
	for _, endpoint := range s.Endpoints {
		if err := ctx.Err(); err != nil {
			return err
		}
		u, err := url.Parse(endpoint)
		if err != nil {
			return errors.New("invalid discovery endpoint")
		}
		addr, err := netip.ParseAddrPort(u.Host)
		if err != nil {
			return err
		}
		ok, err := p.client.DeregisterInstance(vo.DeregisterInstanceParam{
			ServiceName: key(s.Name, u.Scheme), Ip: addr.Addr().String(), Port: uint64(addr.Port()),
			GroupName: p.group, Cluster: p.cluster, Ephemeral: true,
		})
		if err != nil || !ok {
			// Kratos Stop returns before cancelling the servers on error.
			// These instances are ephemeral. Keep draining and let closing
			// the SDK session retire them if the registry is offline.
			log.Warn("discovery deregistration failed", "instance", s.ID, "protocol", u.Scheme)
		}
	}
	return nil
}

func (l lookup) GetService(ctx context.Context, name string) ([]*registry.ServiceInstance, error) {
	items, _, err := l.snapshot(ctx, name)
	return items, err
}

func (l lookup) snapshot(ctx context.Context, name string) ([]*registry.ServiceInstance, uint64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	s, err := l.client.GetService(vo.GetServiceParam{
		ServiceName: key(name, l.scheme), GroupName: l.group, Clusters: []string{l.cluster},
	})
	if err != nil {
		return nil, 0, errors.New("discovery read failed")
	}
	items := make([]*registry.ServiceInstance, 0, len(s.Hosts))
	for _, h := range s.Hosts {
		ip, err := netip.ParseAddr(h.Ip)
		if err != nil || !validIP(ip) || h.Port == 0 || h.Port > 65535 || !h.Healthy || !h.Enable || h.Weight <= 0 ||
			h.ClusterName != l.cluster || h.Metadata["kind"] != l.scheme || h.Metadata["id"] == "" {
			continue
		}
		items = append(items, &registry.ServiceInstance{
			ID: h.Metadata["id"], Name: name,
			Endpoints: []string{l.scheme + "://" + netip.AddrPortFrom(ip, uint16(h.Port)).String()},
		})
	}
	return items, s.LastRefTime, nil
}

type watcher struct {
	lookup
	name    string
	ctx     context.Context
	lastRef uint64
	backoff time.Duration
	synced  bool
	failed  atomic.Bool
	sub     *vo.SubscribeParam
	changed chan struct{}
	stop    func() error
}

func (l lookup) Watch(ctx context.Context, name string) (registry.Watcher, error) {
	ctx, cancel := context.WithCancel(ctx)
	w := &watcher{lookup: l, name: name, ctx: ctx, changed: make(chan struct{}, 1)}
	// A notification is only a wake-up. Reading the latest SDK snapshot
	// avoids losing a rapid transition to zero or applying an old callback.
	notify := func(_ []model.Instance, err error) {
		w.failed.Store(err != nil)
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
	w.sub = &vo.SubscribeParam{ServiceName: key(name, l.scheme), GroupName: l.group, Clusters: []string{l.cluster}, SubscribeCallback: notify}
	w.stop = sync.OnceValue(func() error {
		cancel()
		return l.client.Unsubscribe(w.sub)
	})
	if err := l.client.Subscribe(w.sub); err != nil {
		_ = w.Stop()
		return nil, errors.New("discovery subscription failed")
	}
	select {
	case w.changed <- struct{}{}:
	default:
	}
	return w, nil
}

func (w *watcher) Stop() error { return w.stop() }

func (w *watcher) Next() ([]*registry.ServiceInstance, error) {
	for {
		// Poll healthy subscriptions every three seconds. After a failure the
		// retry replaces that poll, and a fresh notification bypasses either wait.
		delay := 3 * time.Second
		if w.backoff > 0 {
			half := w.backoff / 2
			delay = half + rand.N(half)
		}
		select {
		case <-w.ctx.Done():
			return nil, w.ctx.Err()
		case <-w.changed:
		case <-time.After(delay):
		}
		if w.failed.Swap(false) || !w.client.ServerHealthy() {
			return nil, w.retry(errors.New("discovery subscription unavailable"))
		}
		items, ref, err := w.snapshot(w.ctx, w.name)
		if err != nil {
			return nil, w.retry(err)
		}
		w.backoff = 0
		// AsyncUpdateService refreshes LastRefTime even when hosts don't
		// change. Re-reading the same cached entry must never extend its life.
		if !w.synced || ref > w.lastRef {
			w.synced = true
			w.lastRef = ref
			return items, nil
		}
	}
}

func (w *watcher) retry(err error) error {
	// Cap the upper bound before sampling so retries stay jittered at the limit.
	w.backoff = min(max(2*time.Second, 2*w.backoff), 15*time.Second)
	return err
}
