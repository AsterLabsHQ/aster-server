package model

import (
	"context"
	"encoding/json"
)

// SnapshotScope identifies the persistent snapshot stream for a chart.
type SnapshotScope struct {
	Ref          MetricChartRef
	ProjectID    string
	SpaceID      string
	AnchorTypeID string
}

// SnapshotCalculation holds the computed result and public proof for a metric
// chart snapshot refresh prior to persistence.
type SnapshotCalculation struct {
	Scope         SnapshotScope
	ChartRevision int64
	SourceScope   string
	QueryScope    string
	Result        MetricChartSnapshotResult
	ProofJSON     json.RawMessage
}

// ProjectViewUpdatePlan holds the validated result of preparing a project view
// settings update against live project definitions and field ACLs.
type ProjectViewUpdatePlan struct {
	Candidate    SavedView
	Visible      SavedView
	SettingsJSON string
	Unchanged    bool
}

// RelatedViewSettingsContext holds authorized work-item and configured detail
// view facts loaded in the caller's transaction.
type RelatedViewSettingsContext struct {
	CurrentChoices         RelatedViewBindings
	ViewID                 string
	FormID                 string
	ConfigRevision         int64
	HasCollaboratorsPolicy bool
	CanEdit                bool
	ValidateOperations     func(ctx context.Context, operations RecordRelatedViewOperations) error
}
