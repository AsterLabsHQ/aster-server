// Package protohttp joins Kratos' generated, typed HTTP servers to the domain
// adapters. A policy is consumed once at startup, never looked up per request.
package protohttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"

	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/genproto/googleapis/api/httpbody"
	"google.golang.org/protobuf/proto"
)

// Policy is the authenticated domain entry point, in first-match order.
type Policy struct {
	Method, Path, Owner string
	Action              kratos.HandlerFunc
}

type Endpoint struct {
	Method, Path, Owner, ID, RPC, Adapter string
	Handle                                kratos.HandlerFunc
}

type registration struct {
	endpoint Endpoint
	action   *kratos.HandlerFunc
}
type catalog map[kratos.RouteInfo]registration

func (c catalog) add(method, path, owner, id, rpc, adapter string, action *kratos.HandlerFunc, generated kratos.HandlerFunc) {
	key := kratos.RouteInfo{Method: method, Path: path}
	if _, duplicate := c[key]; duplicate {
		panic("duplicate generated binding: " + id)
	}
	c[key] = registration{Endpoint{method, path, owner, id, rpc, adapter, func(ctx kratos.Context) error {
		return generated(&exchange{Context: ctx})
	}}, action}
}

// Bind fails closed on orphaned, duplicate or misowned actions. Registrations
// use the method and path from google.api.http, in the policy catalog's order.
func Bind(policies []Policy) ([]Endpoint, error) {
	c := newCatalog()
	endpoints := make([]Endpoint, 0, len(policies))
	for _, policy := range policies {
		key := kratos.RouteInfo{Method: policy.Method, Path: policy.Path}
		r, ok := c[key]
		if !ok || policy.Owner != r.endpoint.Owner || policy.Action == nil {
			return nil, fmt.Errorf("unmatched HTTP policy: %s %s (%s)", policy.Method, policy.Path, policy.Owner)
		}
		*r.action = policy.Action
		endpoints = append(endpoints, r.endpoint)
		delete(c, key)
	}
	for _, r := range c {
		return nil, fmt.Errorf("missing HTTP policy for %s", r.endpoint.RPC)
	}
	return endpoints, nil
}

type contextKey struct{}

// One exchange per request. Never buffer or decode an unauthenticated body.
// The domain adapter selects its byte limit and checks raw JSON before binding.
type exchange struct {
	kratos.Context
	bodyTarget     any
	request, reply proto.Message
	vars, query    url.Values
	status         int
	result         *projection
	blob           bool
}

func (e *exchange) Value(key any) any {
	if key == (contextKey{}) {
		return e
	}
	return e.Context.Value(key)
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

func invoke[T proto.Message](ctx context.Context, in proto.Message, out T, action kratos.HandlerFunc) (T, error) {
	e, ok := ctx.Value(contextKey{}).(*exchange)
	if !ok || action == nil {
		return out, errors.New("missing HTTP exchange or action")
	}
	e.request, e.reply = in, out
	e.vars, e.query = e.Context.Vars(), e.Context.Query()
	projectParameters(in.ProtoReflect(), e.vars, e.query)
	return out, action(e)
}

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
	if e.blob {
		return e.Context.Blob(e.status, contentType, data)
	}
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
