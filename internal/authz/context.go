package authz

import (
	"database/sql"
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
	platformContextTarget
)

// Context binds one permission and its executing subject to a transaction and
// its platform, tenant, space or project boundary. Live grants and command evidence are evaluated by
// the operation that uses it.
type Context struct {
	tx         *sql.Tx
	subject    Subject
	targetID   string
	permission Permission
}

func NewPlatformContext(tx *sql.Tx, subject Subject, permissionID string) (Context, error) {
	return newContext(tx, subject, subject.TenantID(), "", permissionID, platformContextTarget)
}

func NewTenantContext(tx *sql.Tx, subject Subject, tenantID, permissionID string) (Context, error) {
	return newContext(tx, subject, tenantID, tenantID, permissionID, tenantContextTarget)
}

func NewSpaceContext(tx *sql.Tx, subject Subject, tenantID, spaceID, permissionID string) (Context, error) {
	return newContext(tx, subject, tenantID, spaceID, permissionID, spaceContextTarget)
}

func NewProjectContext(tx *sql.Tx, subject Subject, tenantID, projectID, permissionID string) (Context, error) {
	return newContext(tx, subject, tenantID, projectID, permissionID, projectContextTarget)
}

func newContext(tx *sql.Tx, subject Subject, tenantID, targetID, permissionID string, target contextTarget) (Context, error) {
	if tx == nil || subject.kind == 0 || subject.tenantID != tenantID ||
		(target != platformContextTarget && !validScopeID(targetID)) {
		return Context{}, ErrInvalidContext
	}
	permission, ok := PermissionByID(permissionID)
	if !ok {
		return Context{}, fmt.Errorf("%w: unknown permission point %q", ErrInvalidContext, permissionID)
	}
	if permission.contextTarget != target {
		return Context{}, fmt.Errorf("%w: wrong target for permission point %q", ErrInvalidContext, permissionID)
	}
	if permission.Subjects&subject.kind == 0 {
		return Context{}, ErrSubjectNotAllowed
	}
	return Context{tx: tx, subject: subject, targetID: targetID, permission: permission}, nil
}

func (ctx Context) Transaction() *sql.Tx   { return ctx.tx }
func (ctx Context) Subject() Subject       { return ctx.subject }
func (ctx Context) TenantID() string       { return ctx.subject.tenantID }
func (ctx Context) Permission() Permission { return ctx.permission }

func (ctx Context) SpaceID() string {
	if ctx.permission.contextTarget != spaceContextTarget {
		return ""
	}
	return ctx.targetID
}

func (ctx Context) ProjectID() string {
	if ctx.permission.contextTarget != projectContextTarget {
		return ""
	}
	return ctx.targetID
}
