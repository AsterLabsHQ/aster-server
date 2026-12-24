package model

import "context"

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

// WorkTimeNode is the time on one node of a work item in one workflow.
type WorkTimeNode struct {
	TypeID         string
	WorkflowID     string
	ConfigRevision int64
	Current        bool
	NodeID         string
	Minutes        int64
	EntryCount     int64
}
