package store

import (
	"encoding/json"
	"time"
)

const (
	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

type Principal struct {
	TenantID                   string
	MemberID                   string
	RequestID                  string
	AppID                      string
	InstallationID             string
	AppTokenDigest             [32]byte `json:"-"`
	automation                 *automationPrincipal
	crossSpaceSync             *crossSpaceSyncAuthority
	spaceTemplateSyncLinkID    string
	crossProjectNodeStart      bool
	deliverableAutomaticNode   bool
	crossSpacePrerequisiteWake bool
	automationCause            automationCause
}

func (p Principal) IsApplication() bool {
	return p.AppID != "" || p.InstallationID != "" || p.AppTokenDigest != [32]byte{}
}

type Error struct {
	Code    string
	Message string
	Status  int
}

func (e *Error) Error() string { return e.Message }

type Project struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	SpaceID           string `json:"spaceId"`
	TemplateID        string `json:"templateId,omitempty"`
	TemplateRevision  int64  `json:"templateRevision,omitempty"`
	LifecycleRevision int64  `json:"lifecycleRevision,omitempty"`
}

type Type struct {
	ID               string                   `json:"id"`
	Key              string                   `json:"key"`
	Name             string                   `json:"name"`
	IsTask           bool                     `json:"isTask"`
	Disabled         bool                     `json:"disabled,omitempty"`
	WorkTimeTracking string                   `json:"workTimeTracking,omitempty"`
	OverallSchedule  *WorkItemOverallSchedule `json:"overallSchedule,omitempty"`
	Visibility       string                   `json:"visibility,omitempty"`
	ReadGroupIDs     []string                 `json:"readGroupIds,omitempty"`
	VisibilityRules  []WorkItemVisibilityRule `json:"visibilityRules,omitempty"`
	ActionPolicy     *WorkItemActionPolicy    `json:"actionPolicy,omitempty"`
	Fields           []Field                  `json:"fields"`
	Workflow         *Workflow                `json:"workflow,omitempty"`
}

type Module struct {
	ID              string   `json:"id"`
	TypeID          string   `json:"typeId"`
	Name            string   `json:"name"`
	Icon            string   `json:"icon,omitempty"`
	Hidden          bool     `json:"hidden"`
	DefaultViewID   string   `json:"defaultViewId,omitempty"`
	VisibleGroupIDs []string `json:"visibleGroupIds,omitempty"`
}

type Field struct {
	ID             string               `json:"id"`
	Key            string               `json:"key"`
	Name           string               `json:"name"`
	HelpText       string               `json:"helpText,omitempty"`
	HelpLinks      []FieldHelpLink      `json:"helpLinks,omitempty"`
	Kind           string               `json:"kind"`
	Required       bool                 `json:"required"`
	Options        []Option             `json:"options,omitempty"`
	ReadRoleIDs    []string             `json:"readRoleIds,omitempty"`
	WriteRoleIDs   []string             `json:"writeRoleIds,omitempty"`
	ReadGroupIDs   []string             `json:"readGroupIds,omitempty"`
	WriteGroupIDs  []string             `json:"writeGroupIds,omitempty"`
	Children       []CompoundFieldChild `json:"children,omitempty"`
	CompoundLayout string               `json:"compoundLayout,omitempty"`
	Formula        *FormulaDefinition   `json:"formula,omitempty"`
}

func (field Field) hasReadRestrictions() bool {
	return len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
}

func (field Field) hasWriteRestrictions() bool {
	return len(field.WriteRoleIDs) > 0 || len(field.WriteGroupIDs) > 0
}

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type Relation struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ReverseName    string `json:"reverseName"`
	SourceTypeID   string `json:"sourceTypeId"`
	TargetTypeID   string `json:"targetTypeId"`
	TargetFieldID  string `json:"targetFieldId,omitempty"`
	TargetOptionID string `json:"targetOptionId,omitempty"`
	SourceMax      *int   `json:"sourceMax,omitempty"`
	TargetMax      *int   `json:"targetMax,omitempty"`
}

type Record struct {
	ID                      string                           `json:"id"`
	DisplayCode             string                           `json:"displayCode,omitempty"`
	TypeID                  string                           `json:"typeId"`
	BusinessLineID          string                           `json:"businessLineId,omitempty"`
	Title                   string                           `json:"title"`
	Status                  string                           `json:"status"`
	Values                  map[string]json.RawMessage       `json:"values"`
	Revision                int64                            `json:"revision"`
	OwnerID                 string                           `json:"ownerId,omitempty"`
	AssigneeIDs             []string                         `json:"assigneeIds"`
	PredecessorIDs          []string                         `json:"predecessorIds,omitempty"`
	Workflow                *Workflow                        `json:"workflow,omitempty"`
	Schedule                *Schedule                        `json:"schedule,omitempty"`
	ArchivedAt              *time.Time                       `json:"archivedAt,omitempty"`
	WorkflowID              string                           `json:"workflowId,omitempty"`
	SpaceReleaseRevision    int64                            `json:"spaceReleaseRevision,omitempty"`
	DefinitionSource        *ProjectTemplateDefinitionSource `json:"definitionSource,omitempty"`
	RoleAssignments         map[string][]string              `json:"roleAssignments,omitempty"`
	FlowTransitions         []RecordFlowTransition           `json:"flowTransitions,omitempty"`
	RoleDefinitions         []SpaceRole                      `json:"roleDefinitions,omitempty"`
	HasNodeFlow             bool                             `json:"hasNodeFlow,omitempty"`
	TaskTemplateApplication *CreatedTaskTemplateApplication  `json:"taskTemplateApplication,omitempty"`
	inactiveRoleIDs         []string
	recoveredRevision       int64
}

type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Link struct {
	RelationID string `json:"relationId"`
	SourceID   string `json:"sourceId"`
	TargetID   string `json:"targetId"`
}

type Workspace struct {
	Project                 Project                          `json:"project"`
	Role                    string                           `json:"role"`
	ConfigRevision          int64                            `json:"configRevision,omitempty"`
	Types                   []Type                           `json:"types"`
	Modules                 []Module                         `json:"modules"`
	Relations               []Relation                       `json:"relations"`
	Records                 []Record                         `json:"records"`
	Members                 []Member                         `json:"members"`
	Links                   []Link                           `json:"links"`
	SpaceRelease            *SpaceRelease                    `json:"spaceRelease,omitempty"`
	DefinitionSource        *ProjectTemplateDefinitionSource `json:"definitionSource,omitempty"`
	DefinitionConfiguration *SpaceConfiguration              `json:"definitionConfiguration,omitempty"`
}

type CreateRecordInput struct {
	ExpectedConfigRevision                  *int64                             `json:"expectedConfigRevision,omitempty"`
	ExpectedWorkflowID                      *string                            `json:"expectedWorkflowId,omitempty"`
	ExpectedRoleDefaultsRevision            *int64                             `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedCrossSpaceFieldBindingsRevision *int64                             `json:"expectedCrossSpaceFieldBindingsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision   *int64                             `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	TypeID                                  string                             `json:"typeId"`
	BusinessLineID                          string                             `json:"businessLineId,omitempty"`
	SkipBusinessLineDefault                 bool                               `json:"skipBusinessLineDefault,omitempty"`
	Title                                   string                             `json:"title"`
	Values                                  map[string]json.RawMessage         `json:"values,omitempty"`
	OwnerID                                 string                             `json:"ownerId,omitempty"`
	OwnerNodeID                             string                             `json:"ownerNodeId,omitempty"`
	AssigneeIDs                             []string                           `json:"assigneeIds,omitempty"`
	Schedule                                *Schedule                          `json:"schedule,omitempty"`
	WorkflowID                              string                             `json:"workflowId,omitempty"`
	RoleAssignments                         map[string][]string                `json:"roleAssignments,omitempty"`
	RoleAppearanceOverrides                 map[string]bool                    `json:"roleAppearanceOverrides,omitempty"`
	TaskTemplate                            *CreateRecordTaskTemplateInput     `json:"taskTemplate,omitempty"`
	InitialLinks                            []CreateRecordInitialLink          `json:"initialLinks,omitempty"`
	CrossSpaceFieldValues                   map[string][]CrossSpaceFieldValue  `json:"crossSpaceFieldValues,omitempty"`
	CrossSpaceRelatedView                   *CreateRecordCrossSpaceRelatedView `json:"crossSpaceRelatedView,omitempty"`

	// Copied from the applied template inside the record creation transaction.
	taskTemplateBaseDuration *int
	taskTemplateNewParent    bool
	crossSpaceViewAttachment *resolvedCrossSpaceViewAttachment
}

type CreateRecordInitialLink struct {
	RelationID             string `json:"relationId"`
	Direction              string `json:"direction"`
	RecordID               string `json:"recordId"`
	ViewID                 string `json:"viewId,omitempty"`
	SourceID               string `json:"sourceId,omitempty"`
	ExpectedFormID         string `json:"expectedFormId,omitempty"`
	ExpectedAnchorRevision int64  `json:"expectedAnchorRevision,omitempty"`
}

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

type CreateLinkInput = Link
