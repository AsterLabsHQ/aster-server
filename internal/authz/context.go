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

// Context binds one permission point and its executing subject to the current
// transaction and project. Scope, permission facts, command evidence and audit
// attribution stay with the operation that evaluates them.
type Context struct {
	tx         *sql.Tx
	subject    Subject
	projectID  string
	permission Permission
}

func NewContext(tx *sql.Tx, subject Subject, tenantID, projectID, permissionID string) (Context, error) {
	if tx == nil || subject.kind == 0 || subject.tenantID != tenantID || !validScopeID(projectID) {
		return Context{}, ErrInvalidContext
	}
	permission, ok := PermissionByID(permissionID)
	if !ok {
		return Context{}, fmt.Errorf("%w: unknown permission point %q", ErrInvalidContext, permissionID)
	}
	if permission.Subjects&subject.kind == 0 {
		return Context{}, ErrSubjectNotAllowed
	}
	return Context{tx: tx, subject: subject, projectID: projectID, permission: permission}, nil
}

func (ctx Context) Transaction() *sql.Tx   { return ctx.tx }
func (ctx Context) Subject() Subject       { return ctx.subject }
func (ctx Context) ProjectID() string      { return ctx.projectID }
func (ctx Context) Permission() Permission { return ctx.permission }
