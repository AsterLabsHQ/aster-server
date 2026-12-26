package configmodel

import (
	"encoding/json"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

type NodeAssigneeDefaults struct {
	Mode     string                     `json:"mode"`
	Rules    []NodeAssigneeDefaultRule  `json:"rules"`
	Fallback *NodeAssigneeDefaultSource `json:"fallback,omitempty"`
}

type NodeAssigneeDefaultRule struct {
	ID              string                 `json:"id"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
	BindingKey      string                 `json:"bindingKey,omitempty"`
	RoleIDs         []string               `json:"roleIds,omitempty"`
}

type NodeAssigneeDefaultSource struct {
	BindingKey string   `json:"bindingKey,omitempty"`
	RoleIDs    []string `json:"roleIds,omitempty"`
}

type ProjectNodeConclusion struct {
	Options          []ProjectNodeConclusionOption `json:"options"`
	Comment          string                        `json:"comment"`
	Overall          string                        `json:"overall,omitempty"`
	Rules            []ProjectNodeConclusionRule   `json:"rules,omitempty"`
	FallbackOptionID string                        `json:"fallbackOptionId,omitempty"`
	RequirePass      bool                          `json:"requirePass,omitempty"`
}

type ProjectNodeConclusionOption struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
}

type ProjectNodeConclusionRule struct {
	OptionID             string   `json:"optionId"`
	WhenOptionIDs        []string `json:"whenOptionIds"`
	Comparison           string   `json:"comparison"`
	Percent              *int     `json:"percent,omitempty"`
	Quorum               *int     `json:"quorum,omitempty"`
	Source               string   `json:"source,omitempty"`
	RequiredElementsOnly bool     `json:"requiredElementsOnly,omitempty"`
}

type RecordNodeConclusion struct {
	OptionID          string    `json:"optionId"`
	Outcome           string    `json:"outcome"`
	Source            string    `json:"source"`
	DecidedAt         time.Time `json:"decidedAt"`
	DecidedByMemberID string    `json:"decidedByMemberId"`
	// Blocked marks an overall failure that kept a requirePass node open.
	Blocked bool `json:"blocked,omitempty"`
}

type ProjectNodeFlow struct {
	StartNodeID                 string                              `json:"startNodeId"`
	InProgressStatusID          string                              `json:"inProgressStatusId"`
	CompletedStatusID           string                              `json:"completedStatusId"`
	Nodes                       []ProjectWorkflowNode               `json:"nodes"`
	Edges                       []ProjectNodeEdge                   `json:"edges"`
	ActivityDependencies        []ProjectNodeActivityDependency     `json:"activityDependencies,omitempty"`
	ScheduleRules               []ProjectNodeScheduleRule           `json:"scheduleRules,omitempty"`
	CrossProjectDateRulePresets []ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
	PlanDraftPermissions        *ProjectPlanDraftPermissions        `json:"planDraftPermissions,omitempty"`
}

type ProjectWorkflowNode struct {
	ID                         string                   `json:"id"`
	Name                       string                   `json:"name"`
	ResourceID                 string                   `json:"resourceId,omitempty"`
	Completion                 string                   `json:"completion"`
	AutoCompleteOnDeliverables bool                     `json:"autoCompleteOnDeliverables,omitempty"`
	Restricted                 bool                     `json:"restricted,omitempty"`
	TimeTrackingDisabled       bool                     `json:"timeTrackingDisabled,omitempty"`
	RequireActualWorkTime      bool                     `json:"requireActualWorkTime,omitempty"`
	TrackUnscheduled           bool                     `json:"trackUnscheduled,omitempty"`
	ScheduleRequired           bool                     `json:"scheduleRequired,omitempty"`
	AssigneeMode               string                   `json:"assigneeMode,omitempty"`
	AssigneeDefaults           *NodeAssigneeDefaults    `json:"assigneeDefaults,omitempty"`
	PlanDeliverables           *ProjectPlanDeliverables `json:"planDeliverables,omitempty"`
	Issues                     *ProjectNodeReviewIssues `json:"issues,omitempty"`
	DefaultScheduleMode        string                   `json:"defaultScheduleMode,omitempty"`
	RoleIDs                    []string                 `json:"roleIds"`
	TrimRoleIDs                []string                 `json:"trimRoleIds,omitempty"`
	FormID                     string                   `json:"formId,omitempty"`
	ReturnToNodeIDs            []string                 `json:"returnToNodeIds,omitempty"`
	BaseDurationWorkdays       *int                     `json:"baseDurationWorkdays,omitempty"`
	Milestone                  bool                     `json:"milestone,omitempty"`
	Conclusion                 *ProjectNodeConclusion   `json:"conclusion,omitempty"`
	CompletionTips             string                   `json:"completionTips,omitempty"`
}

type ProjectNodeEdge struct {
	From      string                `json:"from"`
	To        string                `json:"to"`
	Condition *ProjectNodeCondition `json:"condition,omitempty"`
	// ConclusionIDs selects the edge when the source node completes with one of these overall
	// conclusions, so a failed review can take a rework branch.
	ConclusionIDs []string `json:"conclusionIds,omitempty"`
	Otherwise     bool     `json:"otherwise,omitempty"`
}

type ProjectNodeActivityDependency struct {
	TargetNodeID      string `json:"targetNodeId"`
	PredecessorNodeID string `json:"predecessorNodeId"`
	Kind              string `json:"kind"`
	ScheduleLinked    *bool  `json:"scheduleLinked,omitempty"`
}

type ProjectNodeCondition struct {
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

type ProjectNodeResource struct {
	ID                   string   `json:"id"`
	Key                  string   `json:"key"`
	Name                 string   `json:"name"`
	Completion           string   `json:"completion"`
	RoleIDs              []string `json:"roleIds"`
	FormID               string   `json:"formId,omitempty"`
	BaseDurationWorkdays *int     `json:"baseDurationWorkdays,omitempty"`
	// Conclusion is inherited by every node that links this resource.
	Conclusion *ProjectNodeConclusion `json:"conclusion,omitempty"`
	// Generated deliverables are inherited by linked nodes at publication and runtime.
	PlanDeliverables *ProjectPlanDeliverables `json:"planDeliverables,omitempty"`
}

type ProjectNodeReviewIssues struct {
	TypeID          string `json:"typeId"`
	RelationID      string `json:"relationId"`
	BlockCompletion string `json:"blockCompletion,omitempty"`
}

type ProjectNodeScheduleRule struct {
	SourceNodeID   string `json:"sourceNodeId"`
	TargetNodeID   string `json:"targetNodeId"`
	SourceDate     string `json:"sourceDate"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

type ProjectTaskResource struct {
	ID              string                     `json:"id"`
	Key             string                     `json:"key"`
	Name            string                     `json:"name"`
	TypeID          string                     `json:"typeId"`
	WorkflowID      string                     `json:"workflowId,omitempty"`
	InputFieldIDs   []string                   `json:"inputFieldIds,omitempty"`
	Values          map[string]json.RawMessage `json:"values,omitempty"`
	EstimateMinutes *int                       `json:"estimateMinutes,omitempty"`
}

type RecordFlowTransition struct {
	From    string                `json:"from"`
	To      string                `json:"to"`
	RoleIDs []string              `json:"roleIds,omitempty"`
	Form    *RecordTransitionForm `json:"form,omitempty"`
}

type RecordTransitionForm struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

type RecordNodeFlow struct {
	SubmissionProfile string                           `json:"submissionProfile,omitempty"`
	RecordID          string                           `json:"recordId"`
	Revision          int64                            `json:"-"`
	WorkflowID        string                           `json:"workflowId"`
	Status            string                           `json:"status"`
	State             string                           `json:"state"`
	NodeFlow          ProjectNodeFlow                  `json:"nodeFlow"`
	Forms             map[string]*RecordTransitionForm `json:"forms"`
	Nodes             []RecordNode                     `json:"nodes"`
	Attempts          []RecordNodeAttempt              `json:"attempts"`
	HasOlderAttempts  bool                             `json:"hasOlderAttempts"`
}

type RecordNode struct {
	CanSubmit                 bool                          `json:"canSubmit,omitempty"`
	CanSubmitOverride         bool                          `json:"canSubmitOverride,omitempty"`
	SubmissionRevision        RecordNodeRevision            `json:"submissionRevision,omitempty"`
	SubmitFieldIDs            []string                      `json:"submitFieldIds,omitempty"`
	TrimReviewElementRevision RecordNodeRevision            `json:"trimReviewElementRevision,omitempty"`
	AddReviewElementRevision  RecordNodeRevision            `json:"addReviewElementRevision,omitempty"`
	RaiseReviewIssueRevision  RecordNodeRevision            `json:"raiseReviewIssueRevision,omitempty"`
	ActionRevision            RecordNodeRevision            `json:"-"`
	AssigneeRevision          RecordNodeRevision            `json:"assigneeRevision,omitempty"`
	LinkedRoleRevisions       map[string]RecordNodeRevision `json:"linkedRoleRevisions,omitempty"`
	NodeID                    string                        `json:"nodeId"`
	Milestone                 bool                          `json:"milestone,omitempty"`
	Attempt                   int                           `json:"attempt"`
	State                     string                        `json:"state"`
	AssigneeMode              string                        `json:"assigneeMode,omitempty"`
	AssigneeIDs               []string                      `json:"assigneeIds,omitempty"`
	AssignableMemberIDs       []string                      `json:"assignableMemberIds,omitempty"`
	EditableAssigneeRoleIDs   []string                      `json:"editableAssigneeRoleIds,omitempty"`
	CanEditAssignees          bool                          `json:"canEditAssignees,omitempty"`
	CanReadPersonalPlan       bool                          `json:"canReadPersonalPlan,omitempty"`
	CanReadNodeTasks          bool                          `json:"canReadNodeTasks,omitempty"`
	FinishedLate              bool                          `json:"finishedLate,omitempty"`
	ConfirmedMemberIDs        []string                      `json:"confirmedMemberIds"`
	CanConfirm                bool                          `json:"-"`
	ConfirmationCompletes     bool                          `json:"-"`
	CanOverrideConfirmation   bool                          `json:"-"`
	OverrideWritableFieldIDs  []string                      `json:"-"`
	ReturnTargetNodeIDs       []string                      `json:"returnTargetNodeIds,omitempty"`
	WritableFieldIDs          []string                      `json:"-"`
	BlockingReason            string                        `json:"blockingReason,omitempty"`
	// Conclusion is the overall conclusion of the current attempt, including one that keeps it open.
	Conclusion                *RecordNodeConclusion `json:"conclusion,omitempty"`
	ConclusionRequired        bool                  `json:"conclusionRequired,omitempty"`
	Submission                *RecordNodeSubmission `json:"submission,omitempty"`
	CompletingConclusionIDs   []string              `json:"-"`
	OverallConclusionRequired bool                  `json:"-"`
}

// RecordNodeSubmission summarizes the caller's latest submitted action on the
// current attempt of a workflow node.
type RecordNodeSubmission struct {
	ReceiptID   string    `json:"receiptId"`
	Action      string    `json:"action"`
	State       string    `json:"state"`
	Code        string    `json:"code,omitempty"`
	SubmittedAt time.Time `json:"submittedAt"`
}

type RecordNodeAttempt struct {
	NodeID                      string                     `json:"nodeId"`
	Attempt                     int                        `json:"attempt"`
	State                       string                     `json:"state"`
	Votes                       []RecordNodeVote           `json:"votes"`
	SelectedSuccessorIDs        []string                   `json:"selectedSuccessorIds"`
	OpenedAt                    time.Time                  `json:"openedAt"`
	ClosedAt                    *time.Time                 `json:"closedAt,omitempty"`
	InvalidatedAt               *time.Time                 `json:"invalidatedAt,omitempty"`
	ReturningMemberID           string                     `json:"returningMemberId,omitempty"`
	ReturnTargetNodeID          string                     `json:"returnTargetNodeId,omitempty"`
	ReturnReason                string                     `json:"returnReason,omitempty"`
	ArchivedByWorkflowMigration bool                       `json:"archivedByWorkflowMigration,omitempty"`
	MigratedFrom                *RecordNodeMigrationOrigin `json:"migratedFrom,omitempty"`
	MigrationDisposition        string                     `json:"migrationDisposition,omitempty"`
	Conclusion                  *RecordNodeConclusion      `json:"conclusion,omitempty"`
	AutomationCause             automationmodel.Cause      `json:"-"`
}

type RecordNodeMigrationOrigin struct {
	NodeID  string `json:"nodeId"`
	Attempt int    `json:"attempt"`
}

type RecordNodeVote struct {
	MemberID    string     `json:"memberId"`
	ConfirmedAt time.Time  `json:"confirmedAt"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
	// ConclusionID and Comment hold the owner's personal conclusion on a review node.
	ConclusionID string `json:"conclusionId,omitempty"`
	Comment      string `json:"comment,omitempty"`
}

type RoleAppearancePolicy struct {
	Mode          string                `json:"mode"`
	AllowOverride bool                  `json:"allowOverride,omitempty"`
	Groups        []RoleAppearanceGroup `json:"groups,omitempty"`
}

type RoleAppearanceGroup struct {
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
}

type RoleDefaultRule struct {
	ID              string                 `json:"id"`
	RoleID          string                 `json:"roleId"`
	BindingKey      string                 `json:"bindingKey"`
	WorkflowID      string                 `json:"workflowId,omitempty"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
}

type WorkflowSelectionRule struct {
	ID              string                 `json:"id"`
	WorkflowID      string                 `json:"workflowId"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions"`
}
