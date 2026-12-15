package conf

import (
	"net/url"
	"strconv"
	"strings"
)

// HTTP roles are selected by their executable, never by a request or an environment switch.
const (
	RoleIdentity        Role = "identity"
	RoleProject         Role = "project"
	RoleWorkItem        Role = "workitem"
	RolePlanning        Role = "planning"
	RoleInsights        Role = "insights"
	RoleBusinessGateway Role = "business-gateway"
	RoleOpenAPIGateway  Role = "openapi-gateway"
)

var backends = []Role{RoleIdentity, RoleProject, RoleWorkItem, RolePlanning, RoleInsights}

var loopbackPorts = map[Role]string{
	RoleIdentity: "8101", RoleProject: "8102", RoleWorkItem: "8103",
	RolePlanning: "8104", RoleInsights: "8105",
}

func (r Role) Backend() bool { return loopbackPorts[r] != "" }

func (r Role) envPrefix() string {
	return "ONES_" + strings.ReplaceAll(strings.ToUpper(string(r)), "-", "_")
}

func (r Role) listener(getenv func(string) string) (string, string) {
	if r == RoleServe {
		return "ONES_HTTP_ADDR", getenv("ONES_HTTP_ADDR")
	}
	key := r.envPrefix() + "_ADDR"
	if addr := getenv(key); addr != "" {
		return key, addr
	}
	return key, "127.0.0.1:" + loopbackPorts[r]
}

// DiscoveryConfig is limited to process and transport settings. The registry
// adapter owns its provider configuration and credentials.
type DiscoveryConfig struct {
	Dynamic       bool
	GRPCAddr      string
	CA, Cert, Key string
}

func (r Role) ServiceName() string { return "aster." + string(r) }

func loadDiscovery(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	switch getenv("ONES_DISCOVERY_MODE") {
	case "", "static":
		return
	case "dynamic":
		cfg.Discovery.Dynamic = true
	default:
		addIssue("ONES_DISCOVERY_MODE", "ONES_DISCOVERY_MODE must be static or dynamic")
		return
	}
	if !cfg.Role.Backend() {
		return
	}
	if cfg.Role == RoleIdentity {
		cfg.Discovery.GRPCAddr = getenv("ONES_IDENTITY_GRPC_ADDR")
		if cfg.Discovery.GRPCAddr == "" {
			cfg.Discovery.GRPCAddr = "127.0.0.1:9101"
		}
	}
	for key, dst := range map[string]*string{
		"ONES_RPC_CA": &cfg.Discovery.CA, "ONES_RPC_CERT": &cfg.Discovery.Cert, "ONES_RPC_KEY": &cfg.Discovery.Key,
	} {
		*dst = getenv(key)
		if *dst == "" {
			addIssue(key, key+" must point to an internal mTLS file")
		}
	}
}

// Static origins are never consulted in dynamic mode.
func loadUpstreams(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	loadDiscovery(cfg, getenv, addIssue)
	cfg.Upstreams = make(map[Role]*url.URL)
	for _, role := range backends {
		if cfg.Discovery.Dynamic || cfg.Role == RoleIdentity || role != RoleIdentity {
			continue
		}
		key := role.envPrefix() + "_URL"
		raw := getenv(key)
		if raw == "" {
			raw = "http://127.0.0.1:" + loopbackPorts[role]
		}
		origin, err := url.Parse(raw)
		if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") ||
			origin.User != nil || origin.Hostname() == "" || strings.HasSuffix(origin.Host, ":") ||
			origin.EscapedPath() != "" && origin.EscapedPath() != "/" || strings.ContainsAny(raw, "?#") {
			addIssue(key, key+" must be an HTTP or HTTPS origin without credentials, path, query or fragment")
			continue
		}
		if port := origin.Port(); port != "" {
			if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
				addIssue(key, key+" has an invalid port")
				continue
			}
		}
		origin.Path = ""
		cfg.Upstreams[role] = origin
	}
}

// MatchesForwardedHost allows a trusted proxy to confirm, never replace, the original authority.
func MatchesForwardedHost(host string, values []string) bool {
	switch len(values) {
	case 0:
		return true
	case 1:
		value := strings.TrimSpace(values[0])
		return value != "" && !strings.Contains(value, ",") && strings.EqualFold(value, host)
	default:
		return false
	}
}
