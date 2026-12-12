package crossspacecontract

import (
	"context"
	"database/sql"
)

type CrossSpaceLinkQueryInput struct {
	Limit    int
	Cursor   string
	ViewID   string
	SourceID string
}

type CrossSpaceCandidateQueryInput struct {
	RelationID string
	ViewID     string
	SourceID   string
	Search     string
	Adjustable bool
	Limit      int
	Cursor     string
}

type CrossSpaceLinkPage struct {
	Items          []CrossSpaceRecordLink `json:"items"`
	Relations      []CrossSpaceRelation   `json:"relations"`
	NextCursor     string                 `json:"nextCursor,omitempty"`
	ViewColumns    []RecordLinkViewColumn `json:"viewColumns,omitempty"`
	ConfigRevision int64                  `json:"configRevision,omitempty"`
	SourceID       string                 `json:"sourceId,omitempty"`
}

type RecordLinkViewColumn struct {
	Kind  string               `json:"kind"`
	Field *RecordLinkViewField `json:"field,omitempty"`
}

type RecordLinkViewField struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Kind    string                 `json:"kind"`
	Options []CandidateFieldOption `json:"options,omitempty"`
}

type CrossSpaceRelatedViewCreateOption struct {
	ProjectID                       string   `json:"projectId"`
	ProjectName                     string   `json:"projectName"`
	TypeID                          string   `json:"typeId"`
	TypeName                        string   `json:"typeName"`
	ConfigRevision                  int64    `json:"configRevision"`
	CrossSpaceFieldBindingsRevision int64    `json:"crossSpaceFieldBindingsRevision"`
	WorkflowIDs                     []string `json:"workflowIds,omitempty"`
	LinkedFieldIDs                  []string `json:"linkedFieldIds,omitempty"`
	ImplicitFieldIDs                []string `json:"implicitFieldIds,omitempty"`
}

type CrossSpaceRelatedViewCreateOptions struct {
	Items      []CrossSpaceRelatedViewCreateOption `json:"items"`
	Guard      *CrossSpaceRelatedViewGuard         `json:"guard,omitempty"`
	NextCursor string                              `json:"nextCursor,omitempty"`
}

// LinkReadAnchor is the authorized work-item snapshot used for cross-space reads.
type LinkReadAnchor struct {
	LinkRecord
	ConfigRevision int64
	Admin          bool
}

// LinkView contains the resolved configuration and version-bound read policy.
type LinkView struct {
	Relation                  CrossSpaceRelation
	Peer                      CrossSpaceRelationEndpoint
	Direction                 string
	Filter                    *CrossSpaceRelatedViewFilter
	WorkflowIDs               []string
	Columns                   []RecordLinkViewColumn
	Guard                     CrossSpaceRelatedViewGuard
	AdjustmentSearchAvailable bool
	Scope                     func(operation, search string) string
	ReadScope                 func(ctx context.Context, operation, search string) (string, error)
	ProjectLabels             func(context.Context, []CrossSpaceRecordLink) error
	CandidateFilter           func(context.Context, CrossSpaceCandidateQueryInput, string) (ViewCandidateFilter, error)
}

type ViewCandidateFilter struct {
	Scope string
	Apply func(context.Context, CrossSpaceCandidatePage, int) (CrossSpaceCandidatePage, error)
}

// LinkReadCollaborators provide same-transaction work-item and configuration access.
type LinkReadCollaborators struct {
	LoadAnchor             func(context.Context, *sql.Tx, Actor, string, string) (LinkReadAnchor, error)
	ResolveView            func(context.Context, *sql.Tx, Actor, LinkReadAnchor, string, string) (LinkView, error)
	AuthorizeCandidateForm func(context.Context, *sql.Tx, Actor, string) error
	RequireCandidateUpdate func(context.Context, *sql.Tx, Actor, LinkReadAnchor) error
	RequireCreateOptions   func(context.Context, *sql.Tx, Actor, LinkReadAnchor) error
	ReadCreatableType      func(context.Context, *sql.Tx, Actor, CrossSpaceRelatedViewCreateOption, bool) (FieldBindingType, bool, error)
	FilterOperand          func(CrossSpaceRelatedViewFilter) (string, string, error)
}
