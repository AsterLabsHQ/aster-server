package planning

import (
	"context"
	"database/sql"

	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// ProjectEventWriter appends project-scoped audit and outbox events inside the
// caller's write transaction.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error

// AppendProjectEvent invokes fn.
func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return fn(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

// DateRuleBindingsCollaborators supplies transaction-bound read-only peer
// activity verification owned by peer bounded contexts.
type DateRuleBindingsCollaborators struct {
	VerifyEndpoint func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, endpoint planningmodel.CrossProjectPlanEndpoint, write bool) (planningmodel.DateRuleBindingVersion, error)
}

type PersonalPlanAuthorizer func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, nodeID string, write bool) (planningmodel.PersonalPlanAuthority, error)

// PersonalPlanCollaborators supplies transaction-bound read-only work-item,
// workflow-node, and dynamic task projection lookups for node personal plans.
type PersonalPlanCollaborators struct {
	LoadContext func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, nodeID string, write bool) (planningmodel.PersonalPlanContext, error)
}
