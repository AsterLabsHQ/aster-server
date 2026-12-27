package crossspace

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// LinkReadCollaborators provide same-transaction work-item and configuration access.
// LoadAnchor takes activeOnly last: link reads pass it for applications only,
// candidate and creation lists that prepare a write always pass it.
type LinkReadCollaborators struct {
	LoadAnchor             func(context.Context, *sql.Tx, crossspacemodel.Actor, string, string, bool) (crossspacemodel.LinkReadAnchor, error)
	ResolveView            func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.LinkReadAnchor, string, string) (crossspacemodel.LinkView, error)
	AuthorizeCandidateForm func(context.Context, *sql.Tx, crossspacemodel.Actor, string) error
	RequireCandidateUpdate func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.LinkReadAnchor) error
	RequireCreateOptions   func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.LinkReadAnchor) error
	ReadCreatableType      func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.CrossSpaceRelatedViewCreateOption, bool) (crossspacemodel.FieldBindingType, bool, error)
	FilterOperand          func(crossspacemodel.CrossSpaceRelatedViewFilter) (string, string, error)
}
