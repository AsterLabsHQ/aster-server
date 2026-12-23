package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func TestRPCCallersMatchDescriptor(t *testing.T) {
	declared := map[string]bool{}
	for _, m := range pb.Identity_ServiceDesc.Methods {
		declared["/"+pb.Identity_ServiceDesc.ServiceName+"/"+m.MethodName] = true
	}
	for _, s := range pb.Identity_ServiceDesc.Streams {
		declared["/"+pb.Identity_ServiceDesc.ServiceName+"/"+s.StreamName] = true
	}
	for method := range declared {
		if len(rpcCallers[method]) == 0 {
			t.Errorf("%s has no allowed caller", method)
		}
	}
	for method, callers := range rpcCallers {
		if !declared[method] {
			t.Errorf("%s is not a registered RPC", method)
		}
		for _, role := range callers {
			if !role.Backend() || role == conf.RoleIdentity {
				t.Errorf("%s allows %q, which is not a calling service", method, role)
			}
		}
	}
}

func TestEveryRouteHasGateway(t *testing.T) {
	for _, b := range authorizationHTTPBindings(service{}) {
		e := b.entry
		reachable := gatewayAllows(conf.RoleBusinessGateway, e) || gatewayAllows(conf.RoleOpenAPIGateway, e)
		// Agent runtimes and runs authenticate with their own credentials. No
		// gateway forwards those yet, so k8s mode does not serve them.
		agent := e.Credentials == authz.CredentialAgentRuntime || e.Credentials == authz.CredentialAgentRun
		if reachable == agent {
			t.Errorf("%s %s: reachable = %t, agent only = %t", e.Method, e.Path, reachable, agent)
		}
		for _, role := range []conf.Role{"", conf.RoleServe, conf.RoleIdentity, conf.RoleProject, "business-gateway-worker"} {
			if gatewayAllows(role, e) {
				t.Errorf("%s %s admits %q", e.Method, e.Path, role)
			}
		}
	}
}

func TestBackendCallers(t *testing.T) {
	ca := newTestCA(t, 1)
	var log strings.Builder
	backend := startMTLSBackend(t, ca, nil, slog.New(slog.NewTextHandler(&log, nil)))
	type access struct {
		rpc                    bool
		health, business, open bool
	}
	for _, tc := range []struct {
		name, account string // the account this process believes it has
		paths         []string
		want          access
	}{
		{"project API", "project", nil, access{rpc: true}},
		{"insights API", "insights", nil, access{rpc: true}},
		{"identity itself", "identity", nil, access{}},
		{"project worker", "project-worker", nil, access{}},
		{"business gateway", "business-gateway", nil, access{health: true, business: true}},
		{"open API gateway", "openapi-gateway", nil, access{health: true, open: true}},
		{"other namespace", "", []string{"/ns/other/sa/project"}, access{}},
		{"no URI SAN", "", []string{}, access{}},
		{"two URI SANs", "", []string{"/ns/aster/sa/project", "/ns/aster/sa/business-gateway"}, access{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := ca.workload(t, tc.account)
			if tc.paths != nil {
				ca.issue(t, files, tc.paths...)
				// Dynamic mode does not check the local URI SAN.
				files.Mode = conf.DiscoveryDynamic
			}
			id := rpcTestIdentity(t, conf.Config{Role: conf.Role(tc.account), Discovery: files})
			err := authenticateRPC(t.Context(), backend.dialRPC(t, id))
			if tc.want.rpc && err != nil || !tc.want.rpc && status.Code(err) != codes.PermissionDenied {
				t.Errorf("RPC = %v, want allowed %t", err, tc.want.rpc)
			}
			conn, err := backend.dialHTTPS(t, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, route := range []struct {
				method, path string
				allowed      bool
			}{
				{"GET", "/healthz", tc.want.health},
				{"POST", "/open/v1/account/enter:issue", tc.want.business},
				{"POST", "/oauth/token", tc.want.open},
			} {
				code, body, err := getHTTPS(conn, route.method, route.path)
				if err != nil {
					t.Fatal(err)
				}
				denied := code == http.StatusForbidden && strings.Contains(body, "caller_not_allowed")
				if denied == route.allowed || code == http.StatusNotFound {
					t.Errorf("%s %s = %d %s, want allowed %t", route.method, route.path, code, body, route.allowed)
				}
			}
		})
	}
	if out := log.String(); !strings.Contains(out, "spiffe://aster.test/ns/aster/sa/project-worker") {
		t.Errorf("denied caller missing from the log:\n%s", out)
	}
}

// A denied service is misconfigured. Its users did not send a bad credential,
// and the replica that answered is healthy.
func TestDeniedCallerIsNotUnauthenticated(t *testing.T) {
	ca := newTestCA(t, 1)
	logger := slog.New(slog.DiscardHandler)
	endpoints := []string{
		"grpcs://" + startMTLSBackend(t, ca, nil, logger).rpc,
		"grpcs://" + startMTLSBackend(t, ca, nil, logger).rpc,
	}
	d := &rpcDirectory{}
	id := rpcTestIdentity(t, conf.Config{Role: "project-worker", Discovery: ca.workload(t, "project-worker")})
	c, stop, err := newRPCClient(id, d)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	d.publish(t, []*registry.ServiceInstance{{Name: "aster.identity", Endpoints: endpoints[:1]}, {Name: "aster.identity", Endpoints: endpoints[1:]}})
	for range 2 {
		if _, err := c.resolveRPC(t.Context(), "localhost", "", "ones_pat_test"); !errors.Is(err, errIdentityUnavailable) {
			t.Fatalf("denied caller: %v", err)
		}
	}
	checkBothReplicas(t, c, "denied")
}
