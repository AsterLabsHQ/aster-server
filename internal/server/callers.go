package server

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
	"github.com/AsterLabsHQ/aster-server/pkg/tlsidentity"
)

// rpcCallers lists the service accounts allowed to call each internal RPC.
// Anything missing is denied. Workers run under their own accounts and
// inherit nothing from the API of the same service.
var rpcCallers = map[string][]conf.Role{
	pb.Identity_Authenticate_FullMethodName: {conf.RoleProject, conf.RoleWorkItem, conf.RolePlanning, conf.RoleInsights},
}

// callerPolicy authorizes the calling workload by its mTLS service account.
// It runs in k8s mode only: certificates in dynamic mode carry no account.
type callerPolicy struct {
	identity *tlsidentity.Loader
	logger   *slog.Logger
}

func newCallerPolicy(cfg conf.DiscoveryConfig, id *tlsidentity.Loader, logger *slog.Logger) *callerPolicy {
	if cfg.Mode != conf.DiscoveryK8s {
		return nil
	}
	return &callerPolicy{id, logger}
}

func (p *callerPolicy) denied(ctx context.Context, state tls.ConnectionState, target string) {
	uri := ""
	if len(state.VerifiedChains) != 0 {
		if uris := state.VerifiedChains[0][0].URIs; len(uris) != 0 {
			uri = uris[0].String()
		}
	}
	p.logger.WarnContext(ctx, "backend caller denied", "caller", uri, "target", target)
}

func (p *callerPolicy) allowRPC(ctx context.Context, method string) error {
	var state tls.ConnectionState
	if remote, ok := peer.FromContext(ctx); ok {
		if info, ok := remote.AuthInfo.(credentials.TLSInfo); ok {
			state = info.State
		}
	}
	caller, err := p.identity.Caller(state)
	if err != nil {
		return status.Error(codes.Unavailable, "backend identity unavailable")
	}
	if !slices.Contains(rpcCallers[method], conf.Role(caller)) {
		p.denied(ctx, state, method)
		return status.Error(codes.PermissionDenied, "caller not allowed")
	}
	return nil
}

func (p *callerPolicy) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if err := p.allowRPC(ctx, info.FullMethod); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

func (p *callerPolicy) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	if err := p.allowRPC(ss.Context(), info.FullMethod); err != nil {
		return err
	}
	return next(srv, ss)
}

// route admits only the gateways, each on the routes that the generated
// gateway catalog gives it. An idle connection can outlive the local identity,
// so every request checks it again.
func (p *callerPolicy) route(entry routeauth.HTTPEntry, next kratoshttp.HandlerFunc) kratoshttp.HandlerFunc {
	return func(ctx kratoshttp.Context) error {
		state := ctx.Request().TLS
		if state == nil {
			state = &tls.ConnectionState{}
		}
		caller, err := p.identity.Caller(*state)
		if err != nil {
			return writeError(ctx, http.StatusServiceUnavailable, "service_unavailable", "the service identity is unavailable")
		}
		if !gatewayAllows(conf.Role(caller), entry) {
			p.denied(ctx, *state, entry.Method+" "+entry.Path)
			return writeError(ctx, http.StatusForbidden, "caller_not_allowed", "the calling service may not use this route")
		}
		return next(ctx)
	}
}
