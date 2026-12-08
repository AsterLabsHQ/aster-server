package store

import (
	"encoding/json"
	"time"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

const (
	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

type Principal struct {
	TenantID       string
	MemberID       string
	RequestID      string
	AppID          string
	InstallationID string
	appTokenDigest [32]byte
}

func (p Principal) IsApplication() bool {
	return p.AppID != "" || p.InstallationID != "" || p.appTokenDigest != [32]byte{}
}

// Error aliases platform/errs.Error so legacy store code and extracted domain
// packages share one canonical public error representation.
type Error = errs.Error

type Project = definitionkit.Project

type Option = crossspacekit.CandidateFieldOption

type (
	RecordHierarchyParent         = workitemkit.RecordHierarchyParent
	Member                        = workitemkit.Member
	Link                          = workitemkit.Link
	MyWorkQuery                   = workitemkit.MyWorkQuery
	RecordDetailLayout            = workitemkit.RecordDetailLayout
	RecordDetailTab               = workitemkit.RecordDetailTab
	RecordDetailRelatedView       = workitemkit.RecordDetailRelatedView
	RecordDetailRelatedViewSource = workitemkit.RecordDetailRelatedViewSource
	RecordDetailRelatedViewColumn = workitemkit.RecordDetailRelatedViewColumn
)

type Record struct {
	ID                      string                          `json:"id"`
	Parent                  *RecordHierarchyParent          `json:"parent,omitempty"`
	ChildCount              *int64                          `json:"childCount,omitempty"`
	DisplayCode             string                          `json:"displayCode,omitempty"`
	TypeID                  string                          `json:"typeId"`
	BusinessLineID          string                          `json:"businessLineId,omitempty"`
	Title                   string                          `json:"title"`
	Status                  string                          `json:"status"`
	Values                  map[string]json.RawMessage      `json:"values"`
	WorkItemRevision        WorkItemRevision                `json:"-"`
	Revision                int64                           `json:"revision"`
	OwnerID                 string                          `json:"ownerId,omitempty"`
	AssigneeIDs             []string                        `json:"assigneeIds"`
	PredecessorIDs          []string                        `json:"predecessorIds,omitempty"`
	Workflow                *Workflow                       `json:"workflow,omitempty"`
	Schedule                *Schedule                       `json:"schedule,omitempty"`
	ArchivedAt              *time.Time                      `json:"archivedAt,omitempty"`
	WorkflowID              string                          `json:"workflowId,omitempty"`
	RoleAssignments         map[string][]string             `json:"roleAssignments,omitempty"`
	FlowTransitions         []RecordFlowTransition          `json:"flowTransitions,omitempty"`
	RoleDefinitions         []ProjectRoleDefinition         `json:"roleDefinitions,omitempty"`
	HasNodeFlow             bool                            `json:"hasNodeFlow,omitempty"`
	HasNewWorkflowVersion   bool                            `json:"hasNewWorkflowVersion"`
	TaskTemplateApplication *CreatedTaskTemplateApplication `json:"taskTemplateApplication,omitempty"`
	inactiveRoleIDs         []string
	recoveredRevision       int64
}

type Workspace struct {
	Project        Project    `json:"project"`
	Role           string     `json:"role"`
	ConfigRevision int64      `json:"configRevision,omitempty"`
	Types          []Type     `json:"types"`
	Modules        []Module   `json:"modules"`
	Relations      []Relation `json:"relations"`
	Records        []Record   `json:"records"`
	Members        []Member   `json:"members"`
	Links          []Link     `json:"links"`
	// Definition is the project's own definition at ConfigRevision.
	Definition *ProjectDefinition `json:"definition,omitempty"`
}

type MyWorkItem struct {
	Project  Project `json:"project"`
	Record   Record  `json:"record"`
	TypeName string  `json:"typeName"`
}

type MyWorkPage struct {
	Items      []MyWorkItem `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

type CreateRecordInput struct {
	ExpectedConfigRevision                  *int64                                           `json:"expectedConfigRevision,omitempty"`
	ExpectedWorkflowID                      *string                                          `json:"expectedWorkflowId,omitempty"`
	ExpectedRoleDefaultsRevision            *int64                                           `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedCrossSpaceFieldBindingsRevision *int64                                           `json:"expectedCrossSpaceFieldBindingsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision   *int64                                           `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	TypeID                                  string                                           `json:"typeId"`
	BusinessLineID                          string                                           `json:"businessLineId,omitempty"`
	SkipBusinessLineDefault                 bool                                             `json:"skipBusinessLineDefault,omitempty"`
	Title                                   string                                           `json:"title"`
	Values                                  map[string]json.RawMessage                       `json:"values,omitempty"`
	OwnerID                                 string                                           `json:"ownerId,omitempty"`
	OwnerNodeID                             string                                           `json:"ownerNodeId,omitempty"`
	AssigneeIDs                             []string                                         `json:"assigneeIds,omitempty"`
	Schedule                                *Schedule                                        `json:"schedule,omitempty"`
	WorkflowID                              string                                           `json:"workflowId,omitempty"`
	RoleAssignments                         map[string][]string                              `json:"roleAssignments,omitempty"`
	RoleAppearanceOverrides                 map[string]bool                                  `json:"roleAppearanceOverrides,omitempty"`
	TaskTemplate                            *CreateRecordTaskTemplateInput                   `json:"taskTemplate,omitempty"`
	InitialLinks                            []CreateRecordInitialLink                        `json:"initialLinks,omitempty"`
	CrossSpaceFieldValues                   map[string][]CrossSpaceFieldValue                `json:"crossSpaceFieldValues,omitempty"`
	CrossSpaceRelatedView                   *crossspacekit.CreateRecordCrossSpaceRelatedView `json:"crossSpaceRelatedView,omitempty"`
}

type CreateRecordCrossSpaceRelatedView = crossspacekit.CreateRecordCrossSpaceRelatedView

type CreateRecordInitialLink = workitemkit.CreateRecordInitialLink

type UpdateRecordInput struct {
	ExpectedConfigRevision  *int64                     `json:"expectedConfigRevision,omitempty"`
	Revision                int64                      `json:"revision"`
	Title                   *string                    `json:"title,omitempty"`
	BusinessLineID          *string                    `json:"businessLineId,omitempty"`
	Values                  map[string]json.RawMessage `json:"values,omitempty"`
	Status                  *string                    `json:"status,omitempty"`
	AssigneeIDs             []string                   `json:"assigneeIds,omitempty"`
	Schedule                *Schedule                  `json:"schedule,omitempty"`
	RoleAssignments         map[string][]string        `json:"roleAssignments,omitempty"`
	RoleAppearanceOverrides map[string]bool            `json:"roleAppearanceOverrides,omitempty"`
	TransitionValues        map[string]json.RawMessage `json:"transitionValues,omitempty"`
}

type CreateLinkInput = workitemkit.CreateLinkInput
