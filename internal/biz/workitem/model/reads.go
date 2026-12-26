package model

import (
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
)

// Schedule holds optional planned dates and estimate minutes for a work item.
type Schedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

// RecordHierarchyParent identifies a work item's visible hierarchy parent.
type RecordHierarchyParent struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	RelationID string `json:"relationId"`
}

// CreatedTaskTemplateApplication records the task template applied during work-item creation.
type CreatedTaskTemplateApplication struct {
	TemplateID string   `json:"templateId"`
	TaskIDs    []string `json:"taskIds"`
}

// RecordTermination records when, by whom, and why a work item was terminated.
type RecordTermination struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId,omitempty"`
	ReasonID string    `json:"reasonId,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// RecordFreeze records when, by whom, and why a work item was frozen.
type RecordFreeze struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// RecordMoveReference identifies the counterpart work item of a cross-project move.
type RecordMoveReference struct {
	ProjectID   string `json:"projectId"`
	RecordID    string `json:"recordId"`
	DisplayCode string `json:"displayCode,omitempty"`
	Title       string `json:"title"`
}

// Record represents a work item returned across domain, read, and write surfaces.
type Record struct {
	ID                      string                              `json:"id"`
	Parent                  *RecordHierarchyParent              `json:"parent,omitempty"`
	ChildCount              *int64                              `json:"childCount,omitempty"`
	DisplayCode             string                              `json:"displayCode,omitempty"`
	TypeID                  string                              `json:"typeId"`
	SprintID                string                              `json:"sprintId,omitempty"`
	BusinessLineID          string                              `json:"businessLineId,omitempty"`
	Title                   string                              `json:"title"`
	Status                  string                              `json:"status"`
	Values                  map[string]json.RawMessage          `json:"values"`
	WorkItemRevision        WorkItemRevision                    `json:"-"`
	Revision                int64                               `json:"revision"`
	OwnerID                 string                              `json:"ownerId,omitempty"`
	AssigneeIDs             []string                            `json:"assigneeIds"`
	PredecessorIDs          []string                            `json:"predecessorIds,omitempty"`
	Workflow                *configmodel.Workflow               `json:"workflow,omitempty"`
	Schedule                *Schedule                           `json:"schedule,omitempty"`
	ArchivedAt              *time.Time                          `json:"archivedAt,omitempty"`
	Termination             *RecordTermination                  `json:"termination,omitempty"`
	Freeze                  *RecordFreeze                       `json:"freeze,omitempty"`
	MovedFrom               *RecordMoveReference                `json:"movedFrom,omitempty"`
	MovedTo                 *RecordMoveReference                `json:"movedTo,omitempty"`
	WorkflowID              string                              `json:"workflowId,omitempty"`
	RoleAssignments         map[string][]string                 `json:"roleAssignments,omitempty"`
	FlowTransitions         []configmodel.RecordFlowTransition  `json:"flowTransitions,omitempty"`
	RoleDefinitions         []configmodel.ProjectRoleDefinition `json:"roleDefinitions,omitempty"`
	HasNodeFlow             bool                                `json:"hasNodeFlow,omitempty"`
	HasNewWorkflowVersion   bool                                `json:"hasNewWorkflowVersion"`
	TaskTemplateApplication *CreatedTaskTemplateApplication     `json:"taskTemplateApplication,omitempty"`
	inactiveRoleIDs         []string
	recoveredRevision       int64
}

// InactiveRoleIDs returns the internal inactive role IDs loaded from persistence.
func (r Record) InactiveRoleIDs() []string { return r.inactiveRoleIDs }

// SetInactiveRoleIDs updates the internal inactive role IDs on a record.
func (r *Record) SetInactiveRoleIDs(ids []string) { r.inactiveRoleIDs = ids }

// RecoveredRevision returns the internal recovered revision loaded from persistence.
func (r Record) RecoveredRevision() int64 { return r.recoveredRevision }

// SetRecoveredRevision updates the internal recovered revision on a record.
func (r *Record) SetRecoveredRevision(rev int64) { r.recoveredRevision = rev }

// WorkItemSnapshot wraps a Record with its scoped mutation revision for HTTP responses.
type WorkItemSnapshot struct {
	Record
	Revision WorkItemRevision `json:"revision"`
}

// Workspace holds the project workspace bootstrap payload for an authenticated member.
type Workspace struct {
	Project        definitionmodel.Project `json:"project"`
	Role           string                  `json:"role"`
	ConfigRevision int64                   `json:"configRevision,omitempty"`
	Types          []configmodel.Type      `json:"types"`
	Modules        []configmodel.Module    `json:"modules"`
	Relations      []configmodel.Relation  `json:"relations"`
	// Definition is the project's own definition at ConfigRevision.
	Definition *configmodel.ProjectDefinition `json:"definition,omitempty"`
}

// MyWorkQuery holds the parameters for the caller's assigned work items.
type MyWorkQuery struct {
	Limit  int
	Cursor string
	// ByDueDate orders by the due date instead of the project.
	ByDueDate        bool
	IncludeCompleted bool
}

// MyWorkItem represents one assigned work item in the caller's MyWork feed.
type MyWorkItem struct {
	Project        definitionmodel.Project `json:"project"`
	Record         Record                  `json:"record"`
	TypeName       string                  `json:"typeName"`
	StatusName     string                  `json:"statusName,omitempty"`
	StatusCategory string                  `json:"statusCategory,omitempty"`
	StatusColor    string                  `json:"statusColor,omitempty"`
	// DueDate is the earliest due date of the reasons.
	DueDate string         `json:"dueDate,omitempty"`
	Reasons []MyWorkReason `json:"reasons"`
}

const (
	MyWorkReasonAssignee = "assignee"
	MyWorkReasonNode     = "node"
)

// MyWorkReason tells why an item waits for the caller. A node without its own
// due date has the due date of the item.
type MyWorkReason struct {
	Kind     string `json:"kind"`
	NodeID   string `json:"nodeId,omitempty"`
	NodeName string `json:"nodeName,omitempty"`
	DueDate  string `json:"dueDate,omitempty"`
}

// MyWorkDueDate counts the items of one due date, or those without one.
type MyWorkDueDate struct {
	DueDate string `json:"dueDate,omitempty"`
	Count   int    `json:"count"`
}

// MyWorkPage is one cursor-paginated page of assigned work items.
type MyWorkPage struct {
	Items []MyWorkItem `json:"items"`
	// DueDates covers all pages. Only the first page in the order of due dates has it.
	DueDates   []MyWorkDueDate `json:"dueDates,omitempty"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// ProjectRecordSchema represents the caller-visible work-item schema for a project.
type ProjectRecordSchema struct {
	ConfigRevision int64                  `json:"configRevision"`
	Types          []RecordSchemaType     `json:"types"`
	Relations      []configmodel.Relation `json:"relations"`
}

// RecordSchemaType describes one caller-visible work-item type in ProjectRecordSchema.
type RecordSchemaType struct {
	ID                     string                               `json:"id"`
	Key                    string                               `json:"key"`
	Name                   string                               `json:"name"`
	IsTask                 bool                                 `json:"isTask"`
	Disabled               bool                                 `json:"disabled,omitempty"`
	WorkTimeTracking       string                               `json:"workTimeTracking,omitempty"`
	OverallSchedule        *configmodel.WorkItemOverallSchedule `json:"overallSchedule,omitempty"`
	TerminationReasons     []configmodel.TerminationReason      `json:"terminationReasons,omitempty"`
	Sprint                 *configmodel.SprintSettings          `json:"sprint,omitempty"`
	Visibility             string                               `json:"visibility"`
	Fields                 []configmodel.Field                  `json:"fields"`
	PublicFilterFieldIDs   []string                             `json:"publicFilterFieldIds,omitempty"`
	Workflows              []RecordSchemaWorkflow               `json:"workflows"`
	DefaultWorkflowID      string                               `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules []configmodel.WorkflowSelectionRule  `json:"workflowSelectionRules,omitempty"`
}

// RecordSchemaWorkflow describes one workflow option in ProjectRecordSchema.
type RecordSchemaWorkflow struct {
	ID              string                       `json:"id,omitempty"`
	Name            string                       `json:"name,omitempty"`
	InitialStatusID string                       `json:"initialStatusId"`
	Statuses        []configmodel.WorkflowStatus `json:"statuses"`
}

// RecordForm represents a projected create or detail form for a work item.
type RecordForm struct {
	ID                              string                                      `json:"id,omitempty"`
	TypeID                          string                                      `json:"typeId"`
	Context                         string                                      `json:"context"`
	ConfigRevision                  int64                                       `json:"configRevision"`
	RecordRevision                  WorkItemRevision                            `json:"recordRevision,omitempty"`
	LifecycleActions                []string                                    `json:"lifecycleActions,omitzero"`
	Followed                        *bool                                       `json:"followed,omitempty"`
	FollowerCount                   *int64                                      `json:"followerCount,omitempty"`
	SchedulePlanRootID              string                                      `json:"schedulePlanRootId,omitempty"`
	Fields                          []RecordFormField                           `json:"fields"`
	DetailLayout                    *RecordDetailLayout                         `json:"detailLayout,omitempty"`
	ConditionValues                 map[string]json.RawMessage                  `json:"conditionValues,omitempty"`
	RequiredRoleIDs                 []string                                    `json:"requiredRoleIds"`
	CanAssignRoles                  bool                                        `json:"canAssignRoles"`
	RoleDefinitions                 []configmodel.ProjectRoleDefinition         `json:"roleDefinitions,omitempty"`
	Workflows                       []RecordFormWorkflow                        `json:"workflows,omitempty"`
	DefaultWorkflowID               string                                      `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules          []configmodel.WorkflowSelectionRule         `json:"workflowSelectionRules,omitempty"`
	RoleDefaultRules                []configmodel.RoleDefaultRule               `json:"roleDefaultRules,omitempty"`
	RoleDefaultBusinessLineModes    map[string]string                           `json:"roleDefaultBusinessLineModes,omitempty"`
	RoleAppearancePolicies          map[string]configmodel.RoleAppearancePolicy `json:"roleAppearancePolicies,omitempty"`
	RoleAppearanceOptions           []RecordRoleAppearanceOption                `json:"roleAppearanceOptions,omitempty"`
	RoleDefaultBindings             []ProjectRoleDefaultBinding                 `json:"roleDefaultBindings,omitempty"`
	RoleDefaultsRevision            *int64                                      `json:"roleDefaultsRevision,omitempty"`
	BusinessLine                    *RecordBusinessLineCreateForm               `json:"businessLine,omitempty"`
	CrossSpaceFields                []RecordFormCrossSpaceField                 `json:"crossSpaceFields,omitempty"`
	CrossSpaceFieldBindingsRevision *int64                                      `json:"crossSpaceFieldBindingsRevision,omitempty"`
}

// RecordBusinessLineCreateForm describes business-line selection options on a create form.
type RecordBusinessLineCreateForm struct {
	CreateMode                          string                            `json:"createMode"`
	RequiredWhen                        *configmodel.ProjectFormCondition `json:"requiredWhen,omitempty"`
	DirectoryRevision                   int64                             `json:"directoryRevision"`
	DefaultBusinessLineID               string                            `json:"defaultBusinessLineId,omitempty"`
	EffectiveDefaultRoutingKey          string                            `json:"effectiveDefaultRoutingKey,omitempty"`
	EffectiveDefaultAncestorRoutingKeys []string                          `json:"effectiveDefaultAncestorRoutingKeys,omitempty"`
	DefaultIssue                        string                            `json:"defaultIssue,omitempty"`
	Options                             []definitionmodel.BusinessLine    `json:"options"`
}

// RecordFormField represents one projected field in a create or detail form.
type RecordFormField struct {
	configmodel.Field
	ReadOnly     bool                              `json:"readOnly"`
	DefaultValue json.RawMessage                   `json:"defaultValue,omitempty"`
	RequiredWhen *configmodel.ProjectFormCondition `json:"requiredWhen,omitempty"`
}

// RecordFormCrossSpaceField describes a cross-space relation field on a create or detail form.
type RecordFormCrossSpaceField struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Required          bool     `json:"required"`
	ReadOnly          bool     `json:"readOnly"`
	RelationID        string   `json:"relationId,omitempty"`
	Max               *int     `json:"max,omitempty"`
	WorkflowIDs       []string `json:"workflowIds,omitempty"`
	PathSourceFieldID string   `json:"pathSourceFieldId,omitempty"`
}

// RecordRoleAppearanceOption describes an optional role whose appearance can be toggled on a record.
type RecordRoleAppearanceOption struct {
	RoleID string `json:"roleId"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// RecordDetailLayout represents the projected detail page layout for a work item.
type RecordDetailLayout struct {
	Tabs []RecordDetailTab `json:"tabs"`
}

// RecordDetailTab represents one visible tab in a projected detail layout.
type RecordDetailTab struct {
	ID           string                                 `json:"id"`
	Name         string                                 `json:"name"`
	Groups       []configmodel.ProjectDetailLayoutGroup `json:"groups"`
	RelatedViews []RecordDetailRelatedView              `json:"relatedViews,omitempty"`
}

// RecordDetailRelatedView describes a related view embedded in a detail tab.
type RecordDetailRelatedView struct {
	ID      string                          `json:"id"`
	Name    string                          `json:"name"`
	Mode    string                          `json:"mode,omitempty"`
	Sources []RecordDetailRelatedViewSource `json:"sources"`
	Columns []RecordDetailRelatedViewColumn `json:"columns"`
}

// RecordDetailRelatedViewSource describes one relation source in a detail related view.
type RecordDetailRelatedViewSource struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	RelationID        string `json:"relationId,omitempty"`
	Direction         string `json:"direction,omitempty"`
	CrossSpaceFieldID string `json:"crossSpaceFieldId,omitempty"`
	ReadOnly          bool   `json:"readOnly,omitempty"`
}

// RecordDetailRelatedViewColumn describes one built-in column in a detail related view.
type RecordDetailRelatedViewColumn struct {
	Kind string `json:"kind"`
}

// RecordRollups holds the evaluated rollup metrics for one work item.
type RecordRollups struct {
	RecordID       string             `json:"recordId"`
	ConfigRevision int64              `json:"configRevision"`
	Items          []RecordRollupItem `json:"items"`
}

// RecordRollupItem represents one evaluated rollup metric on a work item.
type RecordRollupItem struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Operation  string          `json:"operation"`
	Value      json.RawMessage `json:"value"`
	ExactValue string          `json:"exactValue,omitempty"`
}

// ArchivedRecordPage is one cursor-paginated page of archived work items.
type ArchivedRecordPage struct {
	Items      []Record `json:"items"`
	NextCursor string   `json:"nextCursor,omitempty"`
}

// RecordHistoryChange records one before/after field change in work-item history.
type RecordHistoryChange struct {
	Field   string          `json:"field"`
	FieldID string          `json:"fieldId,omitempty"`
	Before  json.RawMessage `json:"before"`
	After   json.RawMessage `json:"after"`
}

// RecordHistoryActor identifies who triggered a work-item history entry.
type RecordHistoryActor struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind,omitempty"`
	ApplicationID   string `json:"applicationId,omitempty"`
	InstallationID  string `json:"installationId,omitempty"`
	AutomationRunID string `json:"automationRunId,omitempty"`
}

// RecordHistoryEntry represents one history timeline entry for a work item.
type RecordHistoryEntry struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"`
	OccurredAt time.Time          `json:"occurredAt"`
	Actor      RecordHistoryActor `json:"actor"`
	revision   int64
	Data       json.RawMessage       `json:"data"`
	Changes    []RecordHistoryChange `json:"changes,omitempty"`
}

// Revision returns the internal resource revision for history projection.
func (e RecordHistoryEntry) Revision() int64 { return e.revision }

// SetRevision stores the internal resource revision for history projection.
func (e *RecordHistoryEntry) SetRevision(rev int64) { e.revision = rev }

// RecordHistoryPage is one cursor-paginated page of work-item history entries.
type RecordHistoryPage struct {
	Items      []RecordHistoryEntry `json:"items"`
	NextCursor string               `json:"nextCursor,omitempty"`
}

const (
	MaxRecordHistoryQueryRecords    = 50
	MaxRecordHistoryQueryMembers    = 20
	MaxRecordHistoryQueryEventTypes = 50
	MaxRecordHistoryQueryDays       = 366
)

// RecordHistoryQueryInput filters and paginates multi-item work-item history in one project.
type RecordHistoryQueryInput struct {
	RecordIDs  []string   `json:"recordIds,omitempty"`
	MemberIDs  []string   `json:"memberIds,omitempty"`
	EventTypes []string   `json:"eventTypes,omitempty"`
	From       *time.Time `json:"from,omitempty"`
	To         *time.Time `json:"to,omitempty"`
	Limit      int        `json:"limit,omitempty"`
	Cursor     string     `json:"cursor,omitempty"`
}

// RecordHistoryQueryEntry is one single-item history entry tagged with its work item ID.
type RecordHistoryQueryEntry struct {
	RecordHistoryEntry
	RecordID string `json:"recordId"`
}

// RecordHistoryQueryPage is one cursor-paginated page of multi-item history entries.
type RecordHistoryQueryPage struct {
	Items      []RecordHistoryQueryEntry `json:"items"`
	NextCursor string                    `json:"nextCursor,omitempty"`
}

// ProjectSprintQuery filters and paginates sprint work items within a project.
type ProjectSprintQuery struct {
	TypeID string
	State  string
	Limit  int
	Cursor string
}

// SprintSummary describes one sprint work item and its caller-visible progress totals.
type SprintSummary struct {
	ID                       string     `json:"id"`
	DisplayCode              string     `json:"displayCode,omitempty"`
	Title                    string     `json:"title"`
	TypeID                   string     `json:"typeId"`
	Status                   string     `json:"status"`
	State                    string     `json:"state"`
	StartDate                string     `json:"startDate,omitempty"`
	DueDate                  string     `json:"dueDate,omitempty"`
	StartedAt                *time.Time `json:"startedAt,omitempty"`
	CompletedAt              *time.Time `json:"completedAt,omitempty"`
	ItemCount                int        `json:"itemCount"`
	CompletedItemCount       int        `json:"completedItemCount"`
	EstimateMinutes          int64      `json:"estimateMinutes"`
	CompletedEstimateMinutes int64      `json:"completedEstimateMinutes"`
}

// ProjectSprintPage is one cursor-paginated page of project sprints.
type ProjectSprintPage struct {
	Items      []SprintSummary `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// SprintScopeTotals aggregates item count and estimate minutes for one report bucket.
type SprintScopeTotals struct {
	ItemCount       int   `json:"itemCount"`
	EstimateMinutes int64 `json:"estimateMinutes"`
}

// SprintReportItem is one caller-visible work item in a sprint report.
type SprintReportItem struct {
	ID              string     `json:"id"`
	DisplayCode     string     `json:"displayCode,omitempty"`
	Title           string     `json:"title"`
	TypeID          string     `json:"typeId"`
	Status          string     `json:"status"`
	StatusCategory  string     `json:"statusCategory"`
	EstimateMinutes *int       `json:"estimateMinutes,omitempty"`
	Scope           string     `json:"scope"`
	Completed       bool       `json:"completed"`
	RemovedAt       *time.Time `json:"removedAt,omitempty"`
}

// SprintReport summarizes committed, added, removed, completed, and incomplete sprint scope.
type SprintReport struct {
	Sprint     SprintSummary      `json:"sprint"`
	Committed  SprintScopeTotals  `json:"committed"`
	Added      SprintScopeTotals  `json:"added"`
	Removed    SprintScopeTotals  `json:"removed"`
	Completed  SprintScopeTotals  `json:"completed"`
	Incomplete SprintScopeTotals  `json:"incomplete"`
	Items      []SprintReportItem `json:"items"`
}
