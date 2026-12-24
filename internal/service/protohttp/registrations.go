package protohttp

import (
	"fmt"
	"net/http"
	"sync"

	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/gorilla/mux"
	pb "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	identity "github.com/AsterLabsHQ/aster-proto/business/identity/v1"
	insights "github.com/AsterLabsHQ/aster-proto/business/insights/v1"
	planning "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	project "github.com/AsterLabsHQ/aster-proto/business/project/v1"
	agent "github.com/AsterLabsHQ/aster-proto/business/support/agent/identity/v1"
	agenttools "github.com/AsterLabsHQ/aster-proto/business/support/agent/workitem/v1"
	workitem "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	sharedidentity "github.com/AsterLabsHQ/aster-proto/common/identity/v1"
	sharedinsights "github.com/AsterLabsHQ/aster-proto/common/insights/v1"
	sharedplanning "github.com/AsterLabsHQ/aster-proto/common/planning/v1"
	sharedproject "github.com/AsterLabsHQ/aster-proto/common/project/v1"
	sharedworkitem "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	oauth "github.com/AsterLabsHQ/aster-proto/openapi/oauth/v1"
	"github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// The private Kratos router is never served. Its terminal middleware dispatches
// directly to the authenticated action, so no per-method service stubs are
// required. Register each shared service once, never via both SDK aliases.
func register(s *kratos.Server) {
	sharedidentity.RegisterApplicationsAPIHTTPServer(s, nil)
	sharedidentity.RegisterDirectoryAPIHTTPServer(s, nil)
	identity.RegisterAgentsAPIHTTPServer(s, nil)
	identity.RegisterBusinessApplicationsAPIHTTPServer(s, nil)
	identity.RegisterBusinessDirectoryAPIHTTPServer(s, nil)
	identity.RegisterSessionsAPIHTTPServer(s, nil)
	agent.RegisterControlAgentsAPIHTTPServer(s, nil)
	agenttools.RegisterControlAgentToolsAPIHTTPServer(s, nil)
	oauth.RegisterOAuthApplicationsAPIHTTPServer(s, nil)

	sharedproject.RegisterProjectsAPIHTTPServer(s, nil)
	project.RegisterAutomationAPIHTTPServer(s, nil)
	project.RegisterDefinitionsAPIHTTPServer(s, nil)
	project.RegisterNotificationsAPIHTTPServer(s, nil)
	project.RegisterBusinessProjectsAPIHTTPServer(s, nil)
	project.RegisterSpacesAPIHTTPServer(s, nil)
	project.RegisterTemplatesAPIHTTPServer(s, nil)

	sharedworkitem.RegisterBatchAPIHTTPServer(s, nil)
	sharedworkitem.RegisterCrossSpaceAPIHTTPServer(s, nil)
	sharedworkitem.RegisterFilesAPIHTTPServer(s, nil)
	sharedworkitem.RegisterRecordsAPIHTTPServer(s, nil)
	sharedworkitem.RegisterRelationsAPIHTTPServer(s, nil)
	sharedworkitem.RegisterWorkflowAPIHTTPServer(s, nil)
	workitem.RegisterAgentToolsAPIHTTPServer(s, nil)
	workitem.RegisterBusinessBatchAPIHTTPServer(s, nil)
	workitem.RegisterCollaborationAPIHTTPServer(s, nil)
	workitem.RegisterBusinessCrossSpaceAPIHTTPServer(s, nil)
	workitem.RegisterBusinessRecordsAPIHTTPServer(s, nil)
	workitem.RegisterBusinessWorkflowAPIHTTPServer(s, nil)

	sharedplanning.RegisterBaselinesAPIHTTPServer(s, nil)
	sharedplanning.RegisterPlansAPIHTTPServer(s, nil)
	sharedplanning.RegisterSchedulingAPIHTTPServer(s, nil)
	planning.RegisterBusinessBaselinesAPIHTTPServer(s, nil)
	planning.RegisterCalendarsAPIHTTPServer(s, nil)
	planning.RegisterBusinessPlansAPIHTTPServer(s, nil)
	planning.RegisterBusinessSchedulingAPIHTTPServer(s, nil)
	planning.RegisterWorkTimeAPIHTTPServer(s, nil)

	sharedinsights.RegisterBoardsAPIHTTPServer(s, nil)
	sharedinsights.RegisterChartsAPIHTTPServer(s, nil)
	sharedinsights.RegisterSearchAPIHTTPServer(s, nil)
	sharedinsights.RegisterViewsAPIHTTPServer(s, nil)
	insights.RegisterBusinessBoardsAPIHTTPServer(s, nil)
	insights.RegisterBusinessChartsAPIHTTPServer(s, nil)
	insights.RegisterPanoramaAPIHTTPServer(s, nil)
	insights.RegisterBusinessSearchAPIHTTPServer(s, nil)
	insights.RegisterBusinessViewsAPIHTTPServer(s, nil)
}

type registration struct {
	route.Operation
	handler http.Handler
	output  pb.MessageType
}

// Kratos WalkHandle returns the entire mux for every route. Extract each
// individual handler via the public mux API to keep first-match ordering on
// the real server, without a second route match or exposing another domain.
var registrations = sync.OnceValues(func() (map[route.Binding]registration, error) {
	s := bindingServer()
	register(s)
	router, ok := s.Handler.(*mux.Router)
	if !ok {
		return nil, fmt.Errorf("unexpected Kratos router %T", s.Handler)
	}
	ops := make(map[route.Binding]route.Operation)
	for _, op := range route.Operations() {
		if _, exists := ops[op.Binding]; exists {
			return nil, fmt.Errorf("duplicate HTTP descriptor: %s", op.RPC)
		}
		ops[op.Binding] = op
	}
	handlers := make(map[route.Binding]registration)
	err := router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		path, err := r.GetPathTemplate()
		if err != nil {
			return err
		}
		methods, err := r.GetMethods()
		if err != nil || len(methods) != 1 || r.GetHandler() == nil {
			return fmt.Errorf("invalid Kratos registration: %s", path)
		}
		key := route.Binding{Method: methods[0], Path: path}
		op, ok := ops[key]
		if !ok {
			return fmt.Errorf("unknown or duplicate Kratos route: %v", key)
		}
		out, err := protoregistry.GlobalTypes.FindMessageByName(op.Descriptor.Output().FullName())
		if err != nil || out.Descriptor() != op.Descriptor.Output() {
			return fmt.Errorf("unregistered reply: %s", op.RPC)
		}
		handlers[key] = registration{op, r.GetHandler(), out}
		delete(ops, key)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		return nil, fmt.Errorf("missing Kratos route: %s", op.RPC)
	}
	return handlers, nil
})
