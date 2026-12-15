package route

import (
	"maps"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	pb "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	common "github.com/AsterLabsHQ/aster-proto/common/v1"
)

// Binding is the indivisible method/path pair used in an authorization policy.
type Binding struct {
	Method string
	Path   string
}

type Operation struct {
	Binding
	RPC, ID, Owner, Adapter string
	Descriptor              pb.MethodDescriptor
}

// HTTP resolves the generated Kratos Operation constant at policy construction.
// A missing descriptor is a programming error. Never install a fallback route.
func HTTP(rpc string) Binding {
	op, ok := operations()[rpc]
	if !ok {
		panic("no HTTP descriptor for " + rpc)
	}
	return op.Binding
}

func Operations() map[string]Operation { return maps.Clone(operations()) }

// Only inspect files linked into this process. A domain adapter can also run
// on its own, with just the services it imports registered.
var operations = sync.OnceValue(func() map[string]Operation {
	ops := make(map[string]Operation)
	protoregistry.GlobalFiles.RangeFiles(func(file pb.FileDescriptor) bool {
		pkg := string(file.Package())
		if !strings.HasPrefix(pkg, "aster.") {
			return true
		}
		for i := range file.Services().Len() {
			svc := file.Services().Get(i)
			// Complementary v1 service views have distinct descriptor names
			// but share the original Kratos operation namespace on the wire.
			service := string(svc.Name())
			for _, prefix := range []string{"Business", "OAuth", "Control"} {
				service = strings.TrimPrefix(service, prefix)
			}
			for j := range svc.Methods().Len() {
				method := svc.Methods().Get(j)
				if !proto.HasExtension(method.Options(), annotations.E_Http) {
					continue // internal gRPC
				}
				rule := proto.GetExtension(method.Options(), annotations.E_Http).(*annotations.HttpRule)
				opts := proto.GetExtension(method.Options(), common.E_Operation).(*common.Operation)
				rpc := "/" + pkg + "." + service + "/" + string(method.Name())
				if _, exists := ops[rpc]; exists || opts.GetId() == "" || len(rule.AdditionalBindings) != 0 {
					panic("invalid HTTP descriptor: " + rpc)
				}
				ops[rpc] = Operation{
					Binding: binding(rule), RPC: rpc, ID: opts.Id, Owner: strings.TrimSuffix(strings.TrimPrefix(pkg, "aster."), ".v1"),
					Adapter: opts.Adapter.String(), Descriptor: method,
				}
			}
		}
		return true
	})
	return ops
})

func binding(rule *annotations.HttpRule) Binding {
	switch p := rule.Pattern.(type) {
	case *annotations.HttpRule_Get:
		return Binding{http.MethodGet, p.Get}
	case *annotations.HttpRule_Post:
		return Binding{http.MethodPost, p.Post}
	case *annotations.HttpRule_Put:
		return Binding{http.MethodPut, p.Put}
	case *annotations.HttpRule_Patch:
		return Binding{http.MethodPatch, p.Patch}
	case *annotations.HttpRule_Delete:
		return Binding{http.MethodDelete, p.Delete}
	default:
		panic("unsupported HTTP rule: " + rule.String())
	}
}
