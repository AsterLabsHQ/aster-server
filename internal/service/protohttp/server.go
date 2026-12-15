// Package protohttp joins Kratos' generated, typed HTTP servers to the domain
// adapters. A policy is consumed once at startup, never looked up per request.
package protohttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/genproto/googleapis/api/httpbody"
	"google.golang.org/protobuf/proto"

	"github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Policy is the authenticated domain entry point, in first-match order.
type Policy struct {
	Method, Path, Owner string
	Action              kratos.HandlerFunc
}

type Endpoint struct {
	route.Operation
	Handle kratos.HandlerFunc
}

// Bind fails closed on orphaned, duplicate or misowned actions. Registrations
// use the method and path from google.api.http, in the policy catalog's order.
func Bind(policies []Policy) ([]Endpoint, error) {
	all, err := registrations()
	if err != nil {
		return nil, err
	}
	c := maps.Clone(all)
	endpoints := make([]Endpoint, 0, len(policies))
	for _, policy := range policies {
		key := route.Binding{Method: policy.Method, Path: policy.Path}
		r, ok := c[key]
		if !ok || policy.Owner != r.Owner || policy.Action == nil {
			return nil, fmt.Errorf("unmatched HTTP policy: %s %s (%s)", policy.Method, policy.Path, policy.Owner)
		}
		endpoints = append(endpoints, Endpoint{r.Operation, func(ctx kratos.Context) error {
			e := &exchange{Context: ctx, registration: r, action: policy.Action}
			req := ctx.Request()
			ctxWithExchange := context.WithValue(req.Context(), contextKey{}, e)
			r.handler.ServeHTTP(&blobWriter{exchange: e, header: make(http.Header)}, req.WithContext(ctxWithExchange))
			return e.err
		}})
		delete(c, key)
	}
	for _, r := range c {
		return nil, fmt.Errorf("missing HTTP policy for %s", r.RPC)
	}
	return endpoints, nil
}

type contextKey struct{}

// One exchange per request. Never buffer or decode an unauthenticated body.
// The domain adapter selects its byte limit and checks raw JSON before binding.
type exchange struct {
	kratos.Context
	registration   registration
	action         kratos.HandlerFunc
	err            error
	bodyTarget     any
	request, reply proto.Message
	vars, query    url.Values
	status         int
	result         *projection
	blob           bool
}

func current(ctx context.Context) *exchange {
	return ctx.Value(contextKey{}).(*exchange)
}

func bindingServer() *kratos.Server {
	return kratos.NewServer(
		kratos.RequestDecoder(func(r *http.Request, v any) error { return current(r.Context()).Bind(v) }),
		kratos.RequestQueryDecoder(func(r *http.Request, v any) error { return current(r.Context()).BindQuery(v) }),
		kratos.RequestVarsDecoder(func(r *http.Request, v any) error { return current(r.Context()).BindVars(v) }),
		kratos.ResponseEncoder(func(_ http.ResponseWriter, r *http.Request, v any) error { return current(r.Context()).Result(0, v) }),
		kratos.ErrorEncoder(func(_ http.ResponseWriter, r *http.Request, err error) { current(r.Context()).err = err }),
		kratos.Middleware(func(_ middleware.Handler) middleware.Handler { return dispatch }),
	)
}

// The generated handler has set the wire operation and constructed the typed
// input. Run the real server's middleware before the action. Do not automatically
// Validate requests: the authenticated adapter owns body limits and validation.
func dispatch(ctx context.Context, request any) (any, error) {
	e := current(ctx)
	tr, ok := transport.FromServerContext(ctx)
	if !ok || tr.Operation() != e.registration.RPC {
		return nil, errors.New("unexpected Kratos operation")
	}
	return e.Middleware(func(_ context.Context, input any) (any, error) {
		in, ok := input.(proto.Message)
		if !ok || in.ProtoReflect().Descriptor() != e.registration.Descriptor.Input() {
			return nil, errors.New("unexpected generated request")
		}
		e.request, e.reply = in, e.registration.output.New().Interface()
		e.vars, e.query = e.Context.Vars(), e.Context.Query()
		projectParameters(in.ProtoReflect(), e.vars, e.query)
		return e.reply, e.action(e)
	})(e, request)
}

// HttpBody handlers use Blob directly instead of the response encoder.
// Only forward a blob when the domain actually supplied one: HTML, redirects
// and authentication failures may already have committed their own response.
type blobWriter struct {
	exchange *exchange
	header   http.Header
}

func (w *blobWriter) Header() http.Header { return w.header }
func (*blobWriter) WriteHeader(int)       {}
func (w *blobWriter) Write(data []byte) (int, error) {
	if e := w.exchange; e.blob {
		if err := e.Context.Blob(e.status, w.header.Get("Content-Type"), data); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

func (e *exchange) Bind(target any) error {
	e.bodyTarget = target
	return nil
}

func (e *exchange) BindQuery(target any) error {
	msg := target.(proto.Message).ProtoReflect()
	bindParameters(msg, e.Context.Query(), e.Context.Header())
	return nil
}

func (e *exchange) BindVars(target any) error {
	bindPath(target.(proto.Message).ProtoReflect(), e.Context.Vars())
	return nil
}

func (e *exchange) Vars() url.Values  { return e.vars }
func (e *exchange) Query() url.Values { return e.query }

// BindValidatedJSON runs after size, content type, duplicate and null checks.
// Decode the generated body first, then supply the domain's strict DTO decoder.
func (e *exchange) BindValidatedJSON(raw []byte) ([]byte, error) {
	m := e.request.ProtoReflect()
	field := m.Descriptor().Fields().ByName("body")
	if field == nil || field.Message() == nil || e.bodyTarget == nil {
		return nil, errors.New("missing generated body binding")
	}
	body := m.Mutable(field).Message()
	if reflect.TypeOf(e.bodyTarget).Elem() != reflect.TypeOf(body.Interface()) {
		return nil, errors.New("wrong generated body type")
	}
	p, err := bindJSON(body, raw)
	if err != nil {
		return nil, err
	}
	return p.bytes()
}

// Domain errors already carry their public status, envelope and audit fields.
// An HTTP success is encoded only after the generated method returns its reply.
func (e *exchange) JSON(status int, v any) error {
	if status >= 400 {
		return e.Context.JSON(status, v)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	e.status = status
	e.result, err = bindJSON(e.reply.ProtoReflect(), raw)
	return err
}

func (e *exchange) Result(_ int, v any) error {
	// No-content, redirects and failures have already committed their headers.
	if e.result == nil {
		return nil
	}
	if v != e.reply {
		return errors.New("unexpected generated response")
	}
	body, err := e.result.bytes()
	if err != nil {
		return err
	}
	e.Response().Header().Set("Content-Type", "application/json")
	e.Response().WriteHeader(e.status)
	_, err = e.Response().Write(append(body, '\n'))
	return err
}

func (e *exchange) Blob(status int, contentType string, data []byte) error {
	// HTML is written directly by html/template. File and YAML responses pass
	// through google.api.HttpBody, including the negotiated content type.
	if data == nil {
		return nil
	}
	out, ok := e.reply.(*httpbody.HttpBody)
	if !ok {
		return errors.New("unexpected binary response")
	}
	out.ContentType, out.Data = contentType, data
	e.status, e.blob = status, true
	return nil
}
