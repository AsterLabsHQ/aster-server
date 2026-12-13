package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// BindingCollaborators provide same-transaction access to project and work item facts.
type BindingCollaborators struct {
	LockTenantDirectory     func(context.Context, *sql.Tx, string) error
	RequireConfigAdmin      func(context.Context, *sql.Tx, crossspacemodel.Actor, string, bool) (int64, error)
	LoadFieldBindingTypes   func(context.Context, *sql.Tx, string, string, int64) ([]crossspacemodel.FieldBindingType, error)
	ReadPublicCandidateType func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.FieldBindingType, error)
	ReadCandidateSpaceName  func(context.Context, *sql.Tx, crossspacemodel.Actor, string) (string, error)
	ValidateBusinessLines   func(context.Context, *sql.Tx, string, string, []crossspacemodel.ProjectCrossSpaceFieldBinding) error
	AppendBindingEvent      func(context.Context, *sql.Tx, crossspacemodel.Actor, string, int64) error
	NormalizeDraftValues    func(map[string]json.RawMessage) (map[string]json.RawMessage, bool)
	PrepareDraftForm        func(context.Context, *sql.Tx, crossspacemodel.Actor, string, string) (crossspacemodel.DraftCandidateForm, error)
}
