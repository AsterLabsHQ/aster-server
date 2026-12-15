package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"
	"time"

	kratosgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

const (
	identityTimeout           = 3 * time.Second
	identityErrorDomain       = "identity.aster"
	identityUnavailableReason = "IDENTITY_UNAVAILABLE"
)

// Use a dedicated trust root for this internal API. Neither the public
// gateways nor browser clients should have a certificate from it.
func rpcTLS(cfg conf.DiscoveryConfig, server bool) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(cfg.CA)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid RPC trust root")
	}
	t := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	if server {
		t.ClientCAs = roots
		t.ClientAuth = tls.RequireAndVerifyClientCert
	} else {
		t.RootCAs = roots
		t.ServerName = conf.RoleIdentity.ServiceName()
	}
	return t, nil
}

type identityRPC struct {
	pb.UnimplementedIdentityServer
	svc service
}

func newIdentityRPC(cfg conf.Config, deps Config) (*kratosgrpc.Server, error) {
	t, err := rpcTLS(cfg.Discovery, true)
	if err != nil {
		return nil, err
	}
	srv := kratosgrpc.NewServer(kratosgrpc.Address(cfg.Discovery.GRPCAddr), kratosgrpc.Timeout(identityTimeout),
		kratosgrpc.TLSConfig(t), kratosgrpc.DisableReflection(), kratosgrpc.Options(grpc.MaxRecvMsgSize(8192)))
	pb.RegisterIdentityServer(srv, &identityRPC{svc: service{
		addresses: cfg.HTTP.TenantAddresses, tenantLookup: deps.TenantLookup, identity: deps.Identity, openPlatform: deps.OpenPlatform,
	}})
	return srv, nil
}

func (r *identityRPC) Authenticate(ctx context.Context, in *pb.AuthenticateRequest) (*pb.Subject, error) {
	sub, err := r.resolve(ctx, in)
	if err == nil {
		return sub, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, status.FromContextError(err).Err()
	}
	if public, ok := errs.As(err); errors.Is(err, identityapi.ErrUnauthenticated) || ok && (public.Status == 401 || public.Status == 403) {
		return nil, status.Error(codes.Unauthenticated, "invalid credential")
	}
	st, err := status.New(codes.Unavailable, "identity unavailable").WithDetails(&errdetails.ErrorInfo{
		Domain: identityErrorDomain, Reason: identityUnavailableReason,
	})
	if err != nil {
		return nil, status.Error(codes.Internal, "identity unavailable")
	}
	return nil, st.Err()
}

// Check the original Host independently, then perform the same live checks as
// /me. Never accept a tenant, subject or authorization decision from a caller.
func (r *identityRPC) resolve(ctx context.Context, in *pb.AuthenticateRequest) (*pb.Subject, error) {
	site, err := r.svc.requestSite(ctx, &http.Request{Host: in.Host})
	if err != nil {
		return nil, err
	}
	if site.TenantID == "" {
		return nil, identityapi.ErrUnauthenticated
	}
	var auth authenticatedHTTPRequest
	switch c := in.Credential.(type) {
	case *pb.AuthenticateRequest_Session:
		auth, err = r.svc.resolveSession(ctx, site.TenantID, c.Session)
	case *pb.AuthenticateRequest_Bearer:
		auth, err = r.svc.resolveBearer(ctx, site.TenantID, c.Bearer)
	default:
		return nil, identityapi.ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	s := auth.subject
	if s.TenantID() != site.TenantID || !s.MatchesCredential(auth.credential) {
		return nil, identityapi.ErrUnauthenticated
	}
	out := &pb.Subject{TenantId: site.TenantID}
	if s.Kind() == authz.Installation {
		if _, err = r.svc.openPlatform.ApplicationIdentity(ctx, auth.bearer); err != nil {
			return nil, err
		}
		out.Principal = &pb.Subject_Installation{Installation: &pb.Installation{ApplicationId: s.ApplicationID(), InstallationId: s.InstallationID()}}
	} else {
		if _, err = r.svc.identity.Me(ctx, s); err != nil {
			return nil, err
		}
		out.Principal = &pb.Subject_MemberId{MemberId: s.MemberID()}
	}
	return out, nil
}

func newRPCClient(cfg conf.DiscoveryConfig, d discovery.Source) (*identityClient, func(), error) {
	t, err := rpcTLS(cfg, false)
	if err != nil {
		return nil, nil, err
	}
	pool, stop, err := discovery.Watch(d, conf.RoleIdentity.ServiceName(), "grpcs", func(u *url.URL) (*grpc.ClientConn, func(), error) {
		conn, err := grpc.NewClient("passthrough:///"+u.Host, grpc.WithTransportCredentials(credentials.NewTLS(t)),
			grpc.WithNoProxy(), grpc.WithDisableRetry(), grpc.WithDisableServiceConfig())
		if err != nil {
			return nil, nil, err
		}
		return conn, func() { _ = conn.Close() }, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return &identityClient{rpc: pool}, stop, nil
}

func (c *identityClient) resolveRPC(ctx context.Context, host, session, token string) (*pb.Subject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, release, ok := c.rpc.Acquire()
	if !ok {
		return nil, errIdentityUnavailable
	}
	failed := false
	defer func() { release(failed) }()
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, identityTimeout)
	defer cancel()
	if state := httpbase.Current(ctx); state != nil {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-request-id", state.RequestID)
	}
	req := &pb.AuthenticateRequest{Host: host}
	if session != "" {
		req.Credential = &pb.AuthenticateRequest_Session{Session: session}
	} else {
		req.Credential = &pb.AuthenticateRequest_Bearer{Bearer: token}
	}
	sub, err := pb.NewIdentityClient(conn).Authenticate(ctx, req)
	// A disconnect can race the local RPC timeout. A caller-side timeout
	// must not isolate the replica, even if gRPC returned Unavailable.
	if err := identityContextError(ctx); err != nil {
		return nil, err
	}
	st := status.Convert(err)
	failed = identityTransportFailure(parent, st)
	switch st.Code() {
	case codes.OK:
		return sub, nil
	case codes.Unauthenticated, codes.PermissionDenied:
		return nil, identityapi.ErrUnauthenticated
	case codes.DeadlineExceeded:
		return nil, context.DeadlineExceeded
	case codes.Canceled:
		return nil, context.Canceled
	default:
		return nil, errIdentityUnavailable
	}
}

func identityContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The deadline can pass before the context timer runs.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// A slow identity backend can time out without sending any response headers.
func identityTransportFailure(parent context.Context, st *status.Status) bool {
	if identityContextError(parent) != nil || st.Code() != codes.Unavailable {
		return false
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == identityErrorDomain {
			return false
		}
	}
	return true
}
