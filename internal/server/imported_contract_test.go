package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	pb "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	identity "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/service/protohttp"
)

// Check the files linked into the actual server, including options, unbound
// messages, field numbers and the internal RPC. Never refresh locks in tests.
func TestProtoRegistry(t *testing.T) {
	raw, err := os.ReadFile("../../tools/protogen/registry.sha256")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		sha, name, ok := strings.Cut(line, "  ")
		if !ok || want[name] != "" {
			t.Fatalf("invalid registry entry: %s", line)
		}
		want[name] = sha
	}
	count := 0
	protoregistry.GlobalFiles.RangeFiles(func(f pb.FileDescriptor) bool {
		if !strings.HasPrefix(string(f.Package()), "aster.") {
			return true
		}
		data, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(f))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != want[f.Path()] {
			t.Errorf("unexpected or changed descriptor %s: %v", f.Path(), err)
		}
		delete(want, f.Path())
		for i := range f.Messages().Len() {
			desc := f.Messages().Get(i)
			typ, err := protoregistry.GlobalTypes.FindMessageByName(desc.FullName())
			if err != nil || typ.Descriptor() != desc ||
				!strings.HasPrefix(reflect.TypeOf(typ.New().Interface()).Elem().PkgPath(), "github.com/AsterLabsHQ/aster-proto/") {
				t.Fatalf("wrong registration for %s", desc.FullName())
			}
			count++
		}
		return true
	})
	if len(want) != 0 || count != 1431 {
		t.Fatalf("missing descriptors %v, got %d messages", want, count)
	}
	if identity.Identity_Authenticate_FullMethodName != "/aster.identity.v1.Identity/Authenticate" ||
		identity.Identity_ServiceDesc.ServiceName != "aster.identity.v1.Identity" {
		t.Fatal("internal identity RPC changed")
	}
	t.Logf("verified %d files, %d top-level message types and %s", strings.Count(string(raw), "\n"), count, identity.Identity_Authenticate_FullMethodName)
}

// Run the registered handlers all the way through their generated response
// type assertions. Substitute only the application actions, leaving the real
// Kratos middleware, mux, operation names and both message types observable.
func TestProtoHTTPTypes(t *testing.T) {
	var calls, actions int
	var ep protohttp.Endpoint
	var in, out proto.Message
	srv := kratos.NewServer(kratos.Middleware(func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, input any) (any, error) {
			calls++
			tr, ok := transport.FromServerContext(ctx)
			if !ok || tr.Operation() != ep.RPC {
				t.Fatal("wrong operation for " + ep.Path)
			}
			in = input.(proto.Message)
			reply, err := next(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			out = reply.(proto.Message)
			return reply, nil
		}
	}))
	policies := authorizationHTTPBindings(service{})
	var probes []protohttp.Policy
	for _, p := range policies {
		probes = append(probes, protohttp.Policy{Method: p.entry.Method, Path: p.entry.Path, Owner: string(p.owner), Action: func(kratos.Context) error {
			actions++
			return nil
		}})
	}
	endpoints, err := protohttp.Bind(probes)
	if err != nil {
		t.Fatal(err)
	}
	root := srv.Route("/")
	for _, e := range endpoints {
		root.Handle(e.Method, e.Path, e.Handle)
	}
	variable := regexp.MustCompile(`\{[^}]+\}`)
	packageOf := func(v any) string { return reflect.TypeOf(v).Elem().PkgPath() }
	t.Log("inventory\tmethod\tpath\toperationId\towner\tbusiness\topenapi\tcredentials\tscopes\twireRPC\tinput\toutput\tsource\tinputPackage\toutputPackage\tadapter")
	for i, e := range endpoints {
		ep = e
		calls, actions = 0, 0
		in, out = nil, nil
		body := strings.NewReader("{")
		req := httptest.NewRequest(ep.Method, variable.ReplaceAllString(ep.Path, httpTestRecordID), body)
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if calls != 1 || actions != 1 || res.Code != http.StatusOK || body.Len() != 1 || in == nil || out == nil ||
			in.ProtoReflect().Descriptor() != ep.Descriptor.Input() || out.ProtoReflect().Descriptor() != ep.Descriptor.Output() {
			t.Fatalf("%s: middleware %d, actions %d, status %d, input %T, output %T, unread %d", ep.RPC, calls, actions, res.Code, in, out, body.Len())
		}
		entry := policies[i].entry
		t.Logf("inventory\t%s\t%s\t%s\t%s\t%t\t%t\t%d\t%q\t%s\t%s\t%s\t%s\t%s\t%s\t%s", ep.Method, ep.Path, ep.ID, ep.Owner,
			gatewayAllows(conf.RoleBusinessGateway, entry), gatewayAllows(conf.RoleOpenAPIGateway, entry), entry.Credentials, entry.ApplicationScopes,
			ep.RPC, ep.Descriptor.Input().FullName(), ep.Descriptor.Output().FullName(), ep.Descriptor.ParentFile().Path(), packageOf(in), packageOf(out), ep.Adapter)
	}
}

func TestProtoHTTPLiteralPrecedence(t *testing.T) {
	var actual string
	var calls int
	srv := testServer(t, &testStore{}, kratos.Middleware(func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, input any) (any, error) {
			tr, _ := transport.FromServerContext(ctx)
			actual = tr.Operation()
			calls++
			return next(ctx, input)
		}
	}))
	for _, tc := range []struct{ path, rpc string }{
		{"/open/v1/projects/demo/records/archived", "/aster.workitem.v1.RecordsAPI/ListArchivedRecords"},
		{"/open/v1/metric-boards/demo/charts/recycle-bin", "/aster.insights.v1.BoardsAPI/ListMetricBoardChartRecycleBin"},
		{"/open/v1/panorama-views/demo/charts/recycle-bin", "/aster.insights.v1.ChartsAPI/ListPanoramaMetricChartRecycleBin"},
		{"/open/v1/projects/demo/views/test/charts/recycle-bin", "/aster.insights.v1.ChartsAPI/ListProjectViewMetricChartRecycleBin"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			actual, calls = "", 0
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)
			if calls != 1 || actual != tc.rpc || res.Code != http.StatusUnauthorized {
				t.Errorf("middleware calls %d, operation %q, status %d", calls, actual, res.Code)
			}
		})
	}
}
