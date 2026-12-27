package model

import (
	"encoding/json"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

// RecordNodeRevision identifies the node-flow snapshot a member acted on.
type RecordNodeRevision = configmodel.RecordNodeRevision

// RecordNodeFlow is the node-flow projection returned by node runtime commands.
type RecordNodeFlow = configmodel.RecordNodeFlow

// RecordWorkflowMigrationOutcome reports how one record was migrated.
type RecordWorkflowMigrationOutcome = configmodel.RecordWorkflowMigrationOutcome

// CrossSpaceFieldValue is one submitted cross-space link field value.
type CrossSpaceFieldValue = crossspacemodel.CrossSpaceFieldValue

// CreateRecordCrossSpaceRelatedView guards record creation from a cross-space related view.
type CreateRecordCrossSpaceRelatedView = crossspacemodel.CreateRecordCrossSpaceRelatedView

// TaskTemplateItemAssignments overrides assignees and roles for one template item.
type TaskTemplateItemAssignments struct {
	AssigneeIDs     *[]string           `json:"assigneeIds,omitempty"`
	RoleAssignments map[string][]string `json:"roleAssignments,omitempty"`
}

// CreateRecordTaskTemplateInput selects the task template applied on creation.
type CreateRecordTaskTemplateInput struct {
	ID                                    string                                 `json:"id,omitempty"`
	ExpectedTemplateID                    *string                                `json:"expectedTemplateId,omitempty"`
	Skip                                  bool                                   `json:"skip,omitempty"`
	AnchorDate                            string                                 `json:"anchorDate,omitempty"`
	ScheduleDirection                     string                                 `json:"scheduleDirection,omitempty"`
	ExpectedCalendarRevision              *int64                                 `json:"expectedCalendarRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision *int64                                 `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	AssigneeIDs                           []string                               `json:"assigneeIds,omitempty"`
	ItemAssignments                       map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
	ItemValues                            map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
}

// CreateWorkItemInput is the public work-item creation command.
type CreateWorkItemInput struct {
	ExpectedConfigRevision                  *int64                             `json:"expectedConfigRevision,omitempty"`
	ExpectedWorkflowID                      *string                            `json:"expectedWorkflowId,omitempty"`
	ExpectedRoleDefaultsRevision            *int64                             `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedCrossSpaceFieldBindingsRevision *int64                             `json:"expectedCrossSpaceFieldBindingsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision   *int64                             `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	TypeID                                  string                             `json:"typeId"`
	PresetID                                string                             `json:"presetId,omitempty"`
	BusinessLineID                          string                             `json:"businessLineId,omitempty"`
	SkipBusinessLineDefault                 bool                               `json:"skipBusinessLineDefault,omitempty"`
	Title                                   string                             `json:"title,omitempty"`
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
}

// MaxCopySubtasks bounds how many readable subtasks one copy may duplicate.
const MaxCopySubtasks = 100

// CopyWorkItemInput configures copying one work item inside the same project.
type CopyWorkItemInput struct {
	Title           *string `json:"title,omitempty"`
	IncludeSubtasks bool    `json:"includeSubtasks,omitempty"`
}

// CopyWorkItemResult is the new work item and the fields, readable by the
// caller, whose values could not be copied completely.
type CopyWorkItemResult struct {
	WorkItemSnapshot `json:"item"`
	DroppedFieldIDs  []string `json:"droppedFieldIds"`
}

// UpdateWorkItemInput is the public work-item update command guarded by the
// scoped work-item revision.
type UpdateWorkItemInput struct {
	ExpectedConfigRevision  *int64                     `json:"expectedConfigRevision,omitempty"`
	Title                   *string                    `json:"title,omitempty"`
	BusinessLineID          *string                    `json:"businessLineId,omitempty"`
	Values                  map[string]json.RawMessage `json:"values,omitempty"`
	Status                  *string                    `json:"status,omitempty"`
	AssigneeIDs             []string                   `json:"assigneeIds,omitempty"`
	Schedule                *Schedule                  `json:"schedule,omitempty"`
	RoleAssignments         map[string][]string        `json:"roleAssignments,omitempty"`
	RoleAppearanceOverrides map[string]bool            `json:"roleAppearanceOverrides,omitempty"`
	TransitionValues        map[string]json.RawMessage `json:"transitionValues,omitempty"`
	Revision                WorkItemRevision           `json:"revision"`
}

const (
	RecordFieldGroupAppend  = "append"
	RecordFieldGroupReplace = "replace"
	RecordFieldGroupRemove  = "remove"
)

// UpdateRecordFieldGroupInput modifies a single group of a compound field
// using optimistic comparison against the expected group rather than an item revision.
type UpdateRecordFieldGroupInput struct {
	FieldID  string          `json:"fieldId"`
	Action   string          `json:"action"`
	Index    *int            `json:"index,omitempty"`
	Expected json.RawMessage `json:"expected,omitempty"`
	Group    json.RawMessage `json:"group,omitempty"`
}

// RecordRecycleBinEntry is one soft-deleted work item visible to the caller.
type RecordRecycleBinEntry struct {
	ID                string           `json:"id"`
	TypeID            string           `json:"typeId"`
	Title             string           `json:"title"`
	DisplayCode       string           `json:"displayCode,omitempty"`
	Revision          WorkItemRevision `json:"revision"`
	DeletedAt         time.Time        `json:"deletedAt"`
	DeletedByMemberID string           `json:"deletedByMemberId,omitempty"`
	ArchivedAt        *time.Time       `json:"archivedAt,omitempty"`
}

// RecordRecycleBinPage is one page of the project work-item recycle bin.
type RecordRecycleBinPage struct {
	Items      []RecordRecycleBinEntry `json:"items"`
	NextCursor string                  `json:"nextCursor,omitempty"`
}

// WorkItemBatchItem identifies one batch target and its scoped revision.
type WorkItemBatchItem struct {
	ID       string           `json:"id"`
	Revision WorkItemRevision `json:"revision,omitempty"`
}

// WorkItemBatchResult reports the revisions written by a batch command.
type WorkItemBatchResult struct {
	ConfigRevision int64               `json:"configRevision"`
	Items          []WorkItemBatchItem `json:"items"`
}

// RecordBatchUpdateInput changes up to 500 work items. Either every item takes
// the shared changes, or each item brings its own changes.
type RecordBatchUpdateInput struct {
	ExpectedConfigRevision int64                             `json:"expectedConfigRevision"`
	Items                  []RecordBatchUpdateItem           `json:"items"`
	Values                 map[string]RecordBatchFieldChange `json:"values,omitempty"`
	AssigneeIDs            *RecordBatchAssigneeChange        `json:"assigneeIds,omitempty"`
	SprintID               RecordBatchSprint                 `json:"sprintId,omitzero"`
	Schedule               *Schedule                         `json:"schedule,omitempty"`
	PreviewHash            string                            `json:"previewHash,omitempty"`
	IdempotencyKey         string                            `json:"-"`
}

// RecordBatchUpdateItem names one work item and the changes that only it takes.
type RecordBatchUpdateItem struct {
	ID          string                            `json:"id"`
	Revision    WorkItemRevision                  `json:"revision"`
	Title       *string                           `json:"title,omitempty"`
	Values      map[string]RecordBatchFieldChange `json:"values,omitempty"`
	AssigneeIDs *RecordBatchAssigneeChange        `json:"assigneeIds,omitempty"`
	SprintID    RecordBatchSprint                 `json:"sprintId,omitzero"`
	Schedule    *Schedule                         `json:"schedule,omitempty"`
}

// Changed reports whether the item brings changes of its own.
func (item RecordBatchUpdateItem) Changed() bool {
	return item.Title != nil || item.Values != nil || item.SprintID.Changed() || item.AssigneeIDs != nil || item.Schedule != nil
}

// RecordBatchFieldError names one rejected change by its field or built-in property.
type RecordBatchFieldError struct {
	FieldID  string `json:"fieldId,omitempty"`
	Property string `json:"property,omitempty"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// RecordBatchUpdatePreviewItem reports whether one batch target can change.
type RecordBatchUpdatePreviewItem struct {
	ID          string                  `json:"id"`
	Allowed     bool                    `json:"allowed"`
	WillArchive bool                    `json:"willArchive,omitempty"`
	Code        string                  `json:"code,omitempty"`
	Message     string                  `json:"message,omitempty"`
	FieldErrors []RecordBatchFieldError `json:"fieldErrors,omitempty"`
}

// RecordBatchUpdatePreview is the dry-run result of a batch command.
type RecordBatchUpdatePreview struct {
	ConfigRevision int64                          `json:"configRevision"`
	CanApply       bool                           `json:"canApply"`
	Items          []RecordBatchUpdatePreviewItem `json:"items"`
	PreviewHash    string                         `json:"previewHash,omitempty"`
}

// RecordBatchTransitionItem moves one work item to a target status.
type RecordBatchTransitionItem struct {
	ID               string                     `json:"id"`
	Revision         WorkItemRevision           `json:"revision"`
	Status           string                     `json:"status"`
	Values           map[string]json.RawMessage `json:"values,omitempty"`
	AssigneeIDs      []string                   `json:"assigneeIds,omitzero"`
	TransitionValues map[string]json.RawMessage `json:"transitionValues,omitempty"`
}

// RecordBatchTransitionInput transitions up to 50 work items.
type RecordBatchTransitionInput struct {
	ExpectedConfigRevision int64                       `json:"expectedConfigRevision"`
	Items                  []RecordBatchTransitionItem `json:"items"`
	Placement              *RecordPlacement            `json:"placement,omitempty"`
	PreviewHash            string                      `json:"previewHash,omitempty"`
	IdempotencyKey         string                      `json:"-"`
}

// RecordTransitionTarget reports whether a work item can move to one status.
type RecordTransitionTarget struct {
	Status       string `json:"status"`
	Allowed      bool   `json:"allowed"`
	HasForm      bool   `json:"hasForm,omitempty"`
	RequiresForm bool   `json:"requiresForm,omitempty"`
	WillArchive  bool   `json:"willArchive,omitempty"`
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
}

// RecordTransitionTargetItem lists the direct transitions of one work item.
type RecordTransitionTargetItem struct {
	ID           string                   `json:"id"`
	Status       string                   `json:"status,omitempty"`
	Code         string                   `json:"code,omitempty"`
	Message      string                   `json:"message,omitempty"`
	Targets      []RecordTransitionTarget `json:"targets"`
	NodeTargets  []RecordNodeTarget       `json:"nodeTargets,omitempty"`
	BatchAllowed bool                     `json:"batchAllowed"`
}

// RecordNodeReference names a node of the workflow version that a work item uses.
type RecordNodeReference struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RecordNodeTarget reports what one action on an active node would do. Waits
// means that a submission is accepted but takes effect only later; the code
// then tells what it waits for.
type RecordNodeTarget struct {
	Node               RecordNodeReference   `json:"node"`
	Attempt            int                   `json:"attempt"`
	Revision           RecordNodeRevision    `json:"revision,omitempty"`
	Action             string                `json:"action"`
	ReturnTo           *RecordNodeReference  `json:"returnTo,omitempty"`
	Allowed            bool                  `json:"allowed"`
	Waits              bool                  `json:"waits,omitempty"`
	Status             string                `json:"status,omitempty"`
	Opens              []RecordNodeReference `json:"opens,omitempty"`
	HasForm            bool                  `json:"hasForm,omitempty"`
	RequiresForm       bool                  `json:"requiresForm,omitempty"`
	RequiresConclusion bool                  `json:"requiresConclusion,omitempty"`
	CompletionTips     string                `json:"completionTips,omitempty"`
	Code               string                `json:"code,omitempty"`
	Message            string                `json:"message,omitempty"`
}

// RecordTransitionTargets answers where a set of work items can move.
type RecordTransitionTargets struct {
	ConfigRevision int64                        `json:"configRevision"`
	Items          []RecordTransitionTargetItem `json:"items"`
}

// The actions that RecordCapabilityItem can name.
const (
	RecordCapabilityUpdate      = "update"
	RecordCapabilityBatchUpdate = "batchUpdate"
	RecordCapabilityTransition  = "transition"
	RecordCapabilityArchive     = "archive"
	RecordCapabilityUnarchive   = "unarchive"
	RecordCapabilityTerminate   = "terminate"
	RecordCapabilityResume      = "resume"
	RecordCapabilityFreeze      = "freeze"
	RecordCapabilityUnfreeze    = "unfreeze"
	RecordCapabilityDelete      = "delete"
	RecordCapabilityExport      = "export"
	RecordCapabilityChangeType  = "changeType"
)

// TerminateRecordInput terminates one work item with an optional configured reason and note.
type TerminateRecordInput struct {
	Revision WorkItemRevision `json:"revision"`
	ReasonID string           `json:"reasonId,omitempty"`
	Note     string           `json:"note,omitempty"`
}

// ResumeRecordInput resumes one terminated work item with an optional note.
type ResumeRecordInput struct {
	Revision WorkItemRevision `json:"revision"`
	Note     string           `json:"note,omitempty"`
}

// FreezeRecordInput freezes one work item with an optional note.
type FreezeRecordInput struct {
	Revision WorkItemRevision `json:"revision"`
	Note     string           `json:"note,omitempty"`
}

// UnfreezeRecordInput unfreezes one frozen work item with an optional note.
type UnfreezeRecordInput struct {
	Revision WorkItemRevision `json:"revision"`
	Note     string           `json:"note,omitempty"`
}

// RecordCapabilityItem tells what the caller may do with one work item.
type RecordCapabilityItem struct {
	ID               string   `json:"id"`
	Code             string   `json:"code,omitempty"`
	Message          string   `json:"message,omitempty"`
	Actions          []string `json:"actions"`
	WritableFieldIDs []string `json:"writableFieldIds"`
}

// RecordCapabilities answers what the caller may do with a set of work items.
type RecordCapabilities struct {
	ConfigRevision int64                  `json:"configRevision"`
	Items          []RecordCapabilityItem `json:"items"`
}

// RecordBatchLifecycleInput archives, restores, deletes, or recovers up to 50 work items.
type RecordBatchLifecycleInput struct {
	Action                 string              `json:"action"`
	ExpectedConfigRevision int64               `json:"expectedConfigRevision"`
	Items                  []WorkItemBatchItem `json:"items"`
	PreviewHash            string              `json:"previewHash,omitempty"`
	IdempotencyKey         string              `json:"-"`
}

// RecordBatchLifecyclePreviewItem reports whether one lifecycle target can change.
type RecordBatchLifecyclePreviewItem struct {
	ID         string `json:"id"`
	Allowed    bool   `json:"allowed"`
	WillChange bool   `json:"willChange,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

// RecordBatchLifecyclePreview is the dry-run result of a batch lifecycle command.
type RecordBatchLifecyclePreview struct {
	Action         string                            `json:"action"`
	ConfigRevision int64                             `json:"configRevision"`
	CanApply       bool                              `json:"canApply"`
	Items          []RecordBatchLifecyclePreviewItem `json:"items"`
	ExecutionOrder []string                          `json:"executionOrder,omitempty"`
	PreviewHash    string                            `json:"previewHash,omitempty"`
}

// RecordBatchLifecycleResult reports the revisions written by a batch lifecycle command.
type RecordBatchLifecycleResult struct {
	Action         string              `json:"action"`
	ConfigRevision int64               `json:"configRevision"`
	Items          []WorkItemBatchItem `json:"items"`
}

// RecordNodeActionInput is one member command on a work-item node.
type RecordNodeActionInput struct {
	Revision     RecordNodeRevision         `json:"revision"`
	Attempt      int                        `json:"attempt"`
	Action       string                     `json:"action"`
	TargetNodeID string                     `json:"targetNodeId,omitempty"`
	Reason       string                     `json:"reason,omitempty"`
	Values       map[string]json.RawMessage `json:"values,omitempty"`
	// ConclusionID and Comment are the confirming owner's personal conclusion on a review node.
	ConclusionID string `json:"conclusionId,omitempty"`
	Comment      string `json:"comment,omitempty"`
	// OverallConclusionID is chosen by the vote that completes an independent review, or by an override.
	OverallConclusionID string `json:"overallConclusionId,omitempty"`
}

// RecordBatchNodeActionItem is one node command inside a batch node intent.
type RecordBatchNodeActionItem struct {
	ID     string `json:"id"`
	NodeID string `json:"nodeId"`
	RecordNodeActionInput
}

// RecordBatchNodeActionInput confirms or returns nodes on up to 50 work items.
type RecordBatchNodeActionInput struct {
	ExpectedConfigRevision int64                       `json:"expectedConfigRevision"`
	Items                  []RecordBatchNodeActionItem `json:"items"`
	PreviewHash            string                      `json:"previewHash,omitempty"`
	IdempotencyKey         string                      `json:"-"`
}

// RecordNodeIntentReceipt acknowledges an accepted member node intent.
type RecordNodeIntentReceipt struct {
	ID         string    `json:"id"`
	AcceptedAt time.Time `json:"acceptedAt"`
	ExpiresAt  time.Time `json:"expiresAt,omitzero"`
}

// SetRecordNodeAssigneesInput replaces one node's assignees or linked role members.
type SetRecordNodeAssigneesInput struct {
	Revision  RecordNodeRevision `json:"revision"`
	MemberIDs []string           `json:"memberIds"`
	RoleID    string             `json:"roleId,omitempty"`
}

// RecordWorkflowMigrationNodeMapping maps a source node onto a target node.
type RecordWorkflowMigrationNodeMapping struct {
	SourceNodeID string `json:"sourceNodeId"`
	TargetNodeID string `json:"targetNodeId"`
}

// RecordWorkflowMigrationRoleMapping maps a source role onto a target role.
type RecordWorkflowMigrationRoleMapping struct {
	SourceRoleID string `json:"sourceRoleId"`
	TargetRoleID string `json:"targetRoleId"`
}

// RecordWorkflowMigrationRecordInput selects one record and its migration target.
type RecordWorkflowMigrationRecordInput struct {
	RecordID         string                               `json:"recordId"`
	ExpectedRevision WorkItemRevision                     `json:"expectedRevision,omitempty"`
	TargetWorkflowID string                               `json:"targetWorkflowId,omitempty"`
	TargetStatusID   string                               `json:"targetStatusId,omitempty"`
	NodeMappings     []RecordWorkflowMigrationNodeMapping `json:"nodeMappings,omitempty"`
	CompleteNodeIDs  []string                             `json:"completeNodeIds,omitempty"`
	RoleMappings     []RecordWorkflowMigrationRoleMapping `json:"roleMappings,omitempty"`
}

// RecordWorkflowMigrationGroupMapping applies one choice to a migration group.
type RecordWorkflowMigrationGroupMapping struct {
	GroupID  string `json:"groupId"`
	TargetID string `json:"targetId,omitempty"`
	Complete bool   `json:"complete,omitempty"`
}

// RecordWorkflowMigrationInput migrates records onto another workflow.
type RecordWorkflowMigrationInput struct {
	ExpectedConfigRevision int64                                 `json:"expectedConfigRevision"`
	Records                []RecordWorkflowMigrationRecordInput  `json:"records"`
	GroupMappings          []RecordWorkflowMigrationGroupMapping `json:"groupMappings,omitempty"`
}

// RecordWorkflowMigrationOption is one selectable workflow, status, role, or node.
type RecordWorkflowMigrationOption struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Automatic bool   `json:"automatic,omitempty"`
}

// RecordWorkflowMigrationNodeChange describes how one node moves.
type RecordWorkflowMigrationNodeChange struct {
	SourceNodeID string `json:"sourceNodeId,omitempty"`
	TargetNodeID string `json:"targetNodeId,omitempty"`
	SourceName   string `json:"sourceName,omitempty"`
	TargetName   string `json:"targetName,omitempty"`
	SourceState  string `json:"sourceState,omitempty"`
	Action       string `json:"action"`
	State        string `json:"state,omitempty"`
	Disposition  string `json:"disposition,omitempty"`
}

// RecordWorkflowMigrationRoleChange describes how one role's members move.
type RecordWorkflowMigrationRoleChange struct {
	SourceRoleID string `json:"sourceRoleId"`
	SourceName   string `json:"sourceName"`
	TargetRoleID string `json:"targetRoleId,omitempty"`
	TargetName   string `json:"targetName,omitempty"`
	MemberCount  int    `json:"memberCount"`
}

// RecordWorkflowMigrationItem is the preview of one record migration.
type RecordWorkflowMigrationItem struct {
	RecordID         string           `json:"recordId"`
	Title            string           `json:"title"`
	RecordRevision   WorkItemRevision `json:"recordRevision,omitempty"`
	SourceWorkflowID string           `json:"sourceWorkflowId,omitempty"`
	TargetWorkflowID string           `json:"targetWorkflowId,omitempty"`
	// SourceConfigRevision is the project configuration revision whose flow the item runs on.
	SourceConfigRevision int64                               `json:"sourceConfigRevision,omitempty"`
	SourceStatusID       string                              `json:"sourceStatusId"`
	TargetStatusID       string                              `json:"targetStatusId,omitempty"`
	AvailableWorkflows   []RecordWorkflowMigrationOption     `json:"availableWorkflows"`
	AvailableStatuses    []configmodel.WorkflowStatus        `json:"availableStatuses"`
	AvailableRoles       []RecordWorkflowMigrationOption     `json:"availableRoles"`
	SourceNodes          []RecordWorkflowMigrationOption     `json:"sourceNodes"`
	TargetNodes          []RecordWorkflowMigrationOption     `json:"targetNodes"`
	NodeChanges          []RecordWorkflowMigrationNodeChange `json:"nodeChanges"`
	RoleChanges          []RecordWorkflowMigrationRoleChange `json:"roleChanges"`
	Issues               []configmodel.ConfigurationIssue    `json:"issues"`
	Action               string                              `json:"action"`
}

// RecordWorkflowMigrationGroup collects records that share one mapping choice.
type RecordWorkflowMigrationGroup struct {
	ID               string                          `json:"id"`
	Kind             string                          `json:"kind"`
	TypeID           string                          `json:"typeId"`
	SourceWorkflowID string                          `json:"sourceWorkflowId,omitempty"`
	TargetWorkflowID string                          `json:"targetWorkflowId,omitempty"`
	SourceID         string                          `json:"sourceId"`
	SourceName       string                          `json:"sourceName"`
	RecordIDs        []string                        `json:"recordIds"`
	Targets          []RecordWorkflowMigrationOption `json:"targets"`
	CanComplete      bool                            `json:"canComplete,omitempty"`
}

// RecordWorkflowMigrationPreview is the dry-run result of a workflow migration.
type RecordWorkflowMigrationPreview struct {
	ProjectConfigRevision int64                          `json:"projectConfigRevision"`
	Items                 []RecordWorkflowMigrationItem  `json:"items"`
	Groups                []RecordWorkflowMigrationGroup `json:"groups"`
	CanApply              bool                           `json:"canApply"`
	PreviewHash           string                         `json:"previewHash,omitempty"`
}

// RecordWorkflowMigrationResult reports migrated records and outcomes.
type RecordWorkflowMigrationResult struct {
	Items    []Record                         `json:"items"`
	Outcomes []RecordWorkflowMigrationOutcome `json:"outcomes"`
}

// RecordTypeChangeFieldMapping maps one source field onto one target field of the same kind.
type RecordTypeChangeFieldMapping struct {
	SourceFieldID string `json:"sourceFieldId"`
	TargetFieldID string `json:"targetFieldId"`
}

// RecordTypeChangeInput configures changing one work item to another type in the same project.
type RecordTypeChangeInput struct {
	TargetTypeID     string                         `json:"targetTypeId"`
	TargetWorkflowID string                         `json:"targetWorkflowId,omitempty"`
	TargetStatusID   string                         `json:"targetStatusId,omitempty"`
	FieldMappings    []RecordTypeChangeFieldMapping `json:"fieldMappings,omitempty"`
	Values           map[string]json.RawMessage     `json:"values,omitempty"`
	ExpectedRevision WorkItemRevision               `json:"expectedRevision"`
}

// RecordTypeChangeFieldMappingPreview reports where one source field moves, or null when dropped.
type RecordTypeChangeFieldMappingPreview struct {
	SourceFieldID string  `json:"sourceFieldId"`
	TargetFieldID *string `json:"targetFieldId"`
}

// RecordTypeChangeDroppedLink counts links of one relation that cannot move to the target type.
type RecordTypeChangeDroppedLink struct {
	RelationID string `json:"relationId"`
	Count      int    `json:"count"`
}

// RecordTypeChangePreview is the dry-run result of changing one work item's type.
type RecordTypeChangePreview struct {
	PreviewHash        string                                `json:"previewHash,omitempty"`
	Action             string                                `json:"action"`
	TargetWorkflowID   string                                `json:"targetWorkflowId"`
	TargetStatusID     string                                `json:"targetStatusId"`
	AvailableWorkflows []RecordWorkflowMigrationOption       `json:"availableWorkflows"`
	AvailableStatuses  []configmodel.WorkflowStatus          `json:"availableStatuses"`
	Fields             []RecordTypeChangeFieldMappingPreview `json:"fields"`
	MissingFieldIDs    []string                              `json:"missingFieldIds"`
	DroppedLinks       []RecordTypeChangeDroppedLink         `json:"droppedLinks"`
	Issues             []configmodel.ConfigurationIssue      `json:"issues"`
}

// MaxMoveComments caps how many comments a cross-project move copies onto the new item.
const MaxMoveComments = 1000

// RecordMoveOptionMapping maps one source option onto a target option in a mapped field.
type RecordMoveOptionMapping struct {
	SourceFieldID  string `json:"sourceFieldId"`
	SourceOptionID string `json:"sourceOptionId"`
	TargetOptionID string `json:"targetOptionId"`
}

// RecordMoveInput configures previewing or executing a cross-project work-item move.
type RecordMoveInput struct {
	TargetProjectID string                         `json:"targetProjectId"`
	TypeID          string                         `json:"typeId,omitempty"`
	FieldMapping    []RecordTypeChangeFieldMapping `json:"fieldMapping,omitempty"`
	OptionMapping   []RecordMoveOptionMapping      `json:"optionMapping,omitempty"`
	IncludeComments *bool                          `json:"includeComments,omitempty"`
}

// RecordMoveTargetType identifies the resolved work-item type in the target project.
type RecordMoveTargetType struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

// RecordMoveDroppedOption reports a selected source option that cannot be mapped to the target field.
type RecordMoveDroppedOption struct {
	SourceFieldID  string `json:"sourceFieldId"`
	TargetFieldID  string `json:"targetFieldId"`
	SourceOptionID string `json:"sourceOptionId"`
	Label          string `json:"label,omitempty"`
}

// RecordMoveStaysBehind summarizes data that remains on the terminated original item.
type RecordMoveStaysBehind struct {
	RelationCount       int  `json:"relationCount"`
	WorkTimeEntryCount  int  `json:"workTimeEntryCount"`
	HasPlan             bool `json:"hasPlan"`
	FileCount           int  `json:"fileCount"`
	OmittedCommentCount int  `json:"omittedCommentCount"`
}

// RecordMovePreview is the dry-run result of moving one work item to another project.
type RecordMovePreview struct {
	PreviewHash      string                                `json:"previewHash,omitempty"`
	CanMove          bool                                  `json:"canMove"`
	TargetType       *RecordMoveTargetType                 `json:"targetType,omitempty"`
	MappedFields     []RecordTypeChangeFieldMappingPreview `json:"mappedFields"`
	DroppedFieldIDs  []string                              `json:"droppedFieldIds"`
	DroppedOptions   []RecordMoveDroppedOption             `json:"droppedOptions"`
	MissingFieldIDs  []string                              `json:"missingFieldIds"`
	DroppedMemberIDs []string                              `json:"droppedMemberIds"`
	StaysBehind      RecordMoveStaysBehind                 `json:"staysBehind"`
	Blockers         []configmodel.ConfigurationIssue      `json:"blockers"`
}

// MaxSprintScopeItems bounds both scope capture and report details.
const MaxSprintScopeItems = 1000

// MoveSprintItemsInput moves linked items from a sprint to another sprint or out of sprints.
type MoveSprintItemsInput struct {
	Revision       WorkItemRevision `json:"revision"`
	TargetSprintID string           `json:"targetSprintId,omitempty"`
	RecordIDs      *[]string        `json:"recordIds,omitempty"`
}

// MoveSprintItemsSkipped reports one item that could not be moved.
type MoveSprintItemsSkipped struct {
	ID      string `json:"id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// MoveSprintItemsResult summarizes moved and skipped items and the updated sprint revision.
type MoveSprintItemsResult struct {
	Moved     []string                 `json:"moved"`
	Skipped   []MoveSprintItemsSkipped `json:"skipped"`
	Revision  WorkItemRevision         `json:"revision"`
	Remaining int                      `json:"remaining,omitempty"`
}
