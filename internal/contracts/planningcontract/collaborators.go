package planningcontract

import (
	"context"
	"database/sql"
)

// ProjectEventWriter appends project-scoped audit and outbox events inside the
// caller's write transaction.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error

// AppendProjectEvent invokes fn.
func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return fn(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

// DateRuleBindingsCollaborators supplies transaction-bound read-only peer
// activity verification owned by peer bounded contexts.
type DateRuleBindingsCollaborators struct {
	VerifyEndpoint func(ctx context.Context, tx *sql.Tx, actor Actor, endpoint CrossProjectPlanEndpoint, write bool) (DateRuleBindingVersion, error)
}

// PersonalPlanAuthority is the authorized work-item and pinned node state
// needed to project a personal plan in the caller's transaction.
type PersonalPlanAuthority struct {
	ConfiguredMode   string
	RecordRevision   int64
	WorkItemRevision WorkItemRevision
	Owners           []string
	IsOwner          bool
	ProjectAdmin     bool
	CanChangeMode    func(ctx context.Context, phase string) (bool, error)
}

type PersonalPlanAuthorizer func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, nodeID string, write bool) (PersonalPlanAuthority, error)

// PersonalPlanContext carries authorized work-item, workflow-node, and plan
// projection callbacks loaded inside the caller's transaction.
type PersonalPlanContext struct {
	ConfiguredMode   string
	RecordRevision   int64
	WorkItemRevision WorkItemRevision
	Owners           []string
	IsOwner          bool
	CanChangeMode    func(ctx context.Context, phase string) (bool, error)
	LoadNodeBaseline func(ctx context.Context) (*Schedule, error)
	ProjectDynamic   func(ctx context.Context, baseline *Schedule, owners []string) (summary *Schedule, own *Schedule, dynamic RecordNodeDynamicPlan, err error)
}

// PersonalPlanCollaborators supplies transaction-bound read-only work-item,
// workflow-node, and dynamic task projection lookups for node personal plans.
type PersonalPlanCollaborators struct {
	LoadContext func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, nodeID string, write bool) (PersonalPlanContext, error)
}
