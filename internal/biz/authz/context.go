package authz

import (
	"errors"
	"fmt"
)

var (
	ErrInvalidContext    = errors.New("invalid authorization context")
	ErrSubjectNotAllowed = errors.New("subject type is not allowed for this permission point")
)

type contextTarget uint8

const (
	tenantContextTarget contextTarget = iota + 1
	spaceContextTarget
	projectContextTarget
)

// Context binds one permission and its executing subject to a transaction and
// its tenant, space or project boundary. Live grants and command evidence are evaluated by
// the operation that uses it. The data adapter supplies the transaction type T.
type Context[T any] struct {
	tx         *T
	subject    Subject
	targetID   string
	permission Permission
}

func NewTenantContext[T any](tx *T, subject Subject, tenantID, permissionID string) (Context[T], error) {
	return newContext(tx, subject, tenantID, tenantID, permissionID, tenantContextTarget)
}

func NewSpaceContext[T any](tx *T, subject Subject, tenantID, spaceID, permissionID string) (Context[T], error) {
	return newContext(tx, subject, tenantID, spaceID, permissionID, spaceContextTarget)
}

func NewProjectContext[T any](tx *T, subject Subject, tenantID, projectID, permissionID string) (Context[T], error) {
	return newContext(tx, subject, tenantID, projectID, permissionID, projectContextTarget)
}

func newContext[T any](tx *T, subject Subject, tenantID, targetID, permissionID string, target contextTarget) (Context[T], error) {
	if tx == nil || subject.kind == 0 || subject.tenantID != tenantID ||
		!validScopeID(targetID) {
		return Context[T]{}, ErrInvalidContext
	}
	permission, ok := PermissionByID(permissionID)
	if !ok {
		return Context[T]{}, fmt.Errorf("%w: unknown permission point %q", ErrInvalidContext, permissionID)
	}
	if permission.contextTarget != target {
		return Context[T]{}, fmt.Errorf("%w: wrong target for permission point %q", ErrInvalidContext, permissionID)
	}
	if subject.kind == AgentDelegated && (target != projectContextTarget || targetID != subject.projectID) {
		return Context[T]{}, ErrSubjectNotAllowed
	}
	if permission.Subjects&subject.kind == 0 {
		return Context[T]{}, ErrSubjectNotAllowed
	}
	return Context[T]{tx: tx, subject: subject, targetID: targetID, permission: permission}, nil
}

func (ctx Context[T]) Transaction() *T { return ctx.tx }

func (ctx Context[T]) Subject() Subject { return ctx.subject }

func (ctx Context[T]) TenantID() string { return ctx.subject.tenantID }

func (ctx Context[T]) Permission() Permission { return ctx.permission }

func (ctx Context[T]) SpaceID() string {
	if ctx.permission.contextTarget != spaceContextTarget {
		return ""
	}
	return ctx.targetID
}

func (ctx Context[T]) ProjectID() string {
	if ctx.permission.contextTarget != projectContextTarget {
		return ""
	}
	return ctx.targetID
}
