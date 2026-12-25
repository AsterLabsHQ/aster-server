package configmodel

import "encoding/json"

type CompoundFieldChild struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	HelpText     string          `json:"helpText,omitempty"`
	HelpLinks    []FieldHelpLink `json:"helpLinks,omitempty"`
	Kind         string          `json:"kind"`
	Required     bool            `json:"required,omitempty"`
	Options      []Option        `json:"options,omitempty"`
	NumberFormat *NumberFormat   `json:"numberFormat,omitempty"`
}

type ProjectConfig struct {
	Revision            int64                `json:"revision"`
	Types               []Type               `json:"types"`
	Modules             []Module             `json:"modules"`
	Relations           []Relation           `json:"relations"`
	TaskTemplates       []TaskTemplate       `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries `json:"recordNumberSeries,omitzero"`
}

type RecordNumberSeries struct {
	ID      string   `json:"id"`
	Prefix  string   `json:"prefix"`
	TypeIDs []string `json:"typeIds"`
}

type Workflow struct {
	InitialStatusID string               `json:"initialStatusId"`
	Statuses        []WorkflowStatus     `json:"statuses"`
	Transitions     []WorkflowTransition `json:"transitions"`
}

type WorkflowStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Category       string `json:"category"`
	Color          string `json:"color,omitempty"`
	ArchiveOnEnter bool   `json:"archiveOnEnter,omitempty"`
}

type WorkflowTransition struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type Template struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Description         string `json:"description,omitempty"`
	SpaceID             string `json:"spaceId,omitempty"`
	Revision            int64  `json:"revision,omitempty"`
	LifecycleRevision   int64  `json:"lifecycleRevision,omitempty"`
	SampleDataAvailable bool   `json:"sampleDataAvailable,omitempty"`
}

type CreateTemplateInput struct {
	ProjectID              string `json:"projectId,omitempty"`
	CapturePreviewHash     string `json:"capturePreviewHash,omitempty"`
	SpaceID                string `json:"spaceId,omitempty"`
	SourceTemplateID       string `json:"sourceTemplateId,omitempty"`
	SourceTemplateRevision int64  `json:"sourceTemplateRevision,omitempty"`
	Name                   string `json:"name"`
	Description            string `json:"description,omitempty"`
	DraftOnly              bool   `json:"draftOnly,omitempty"`
}

type CreateProjectInput struct {
	Name                         string                               `json:"name"`
	TemplateID                   string                               `json:"templateId,omitempty"`
	TemplateRevision             int64                                `json:"templateRevision,omitempty"`
	TemplateParts                *[]string                            `json:"templateParts,omitempty"`
	SpaceID                      string                               `json:"spaceId,omitempty"`
	GroupMappings                map[string]string                    `json:"groupMappings,omitempty"`
	CrossProjectDateRuleBindings []ProjectCrossProjectDateRuleBinding `json:"crossProjectDateRuleBindings,omitempty"`
	IncludeSampleData            bool                                 `json:"includeSampleData,omitempty"`
	PreviewHash                  string                               `json:"previewHash,omitempty"`
	IdempotencyKey               string                               `json:"-"`
}

type ProjectContentInput struct {
	Revision            int64                `json:"revision"`
	Modules             []Module             `json:"modules,omitempty"`
	TaskTemplates       []TaskTemplate       `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries `json:"recordNumberSeries,omitempty"`
}

type FormulaDefinition struct {
	ResultKind string            `json:"resultKind"`
	Expression FormulaExpression `json:"expression"`
}

type FormulaExpression struct {
	Op             string              `json:"op"`
	FieldID        string              `json:"fieldId,omitempty"`
	RollupID       string              `json:"rollupId,omitempty"`
	StatusCategory string              `json:"statusCategory,omitempty"`
	Kind           string              `json:"kind,omitempty"`
	Value          json.RawMessage     `json:"value,omitempty"`
	Args           []FormulaExpression `json:"args,omitempty"`
}

type FieldHelpLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// NumberFormat controls display formatting for numeric fields without changing storage or computation.
type NumberFormat struct {
	Decimals *int   `json:"decimals,omitempty"`
	Grouping bool   `json:"grouping,omitempty"`
	Style    string `json:"style,omitempty"`
	Unit     string `json:"unit,omitempty"`
}

type Type struct {
	ID                 string                   `json:"id"`
	Key                string                   `json:"key"`
	Name               string                   `json:"name"`
	IsTask             bool                     `json:"isTask"`
	Disabled           bool                     `json:"disabled,omitempty"`
	WorkTimeTracking   string                   `json:"workTimeTracking,omitempty"`
	OverallSchedule    *WorkItemOverallSchedule `json:"overallSchedule,omitempty"`
	TerminationReasons []TerminationReason      `json:"terminationReasons,omitempty"`
	Sprint             *SprintSettings          `json:"sprint,omitempty"`
	Visibility         string                   `json:"visibility,omitempty"`
	ReadGroupIDs       []string                 `json:"readGroupIds,omitempty"`
	VisibilityRules    []WorkItemVisibilityRule `json:"visibilityRules,omitempty"`
	ActionPolicy       *WorkItemActionPolicy    `json:"actionPolicy,omitempty"`
	Fields             []Field                  `json:"fields"`
	Workflow           *Workflow                `json:"workflow,omitempty"`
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
	NumberFormat   *NumberFormat        `json:"numberFormat,omitempty"`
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
	Hierarchy      bool   `json:"hierarchy,omitempty"`
}

type TemplateConfigurationSummary struct {
	WorkItemTypes       int `json:"workItemTypes"`
	Fields              int `json:"fields"`
	AggregateFields     int `json:"aggregateFields,omitempty"`
	Relationships       int `json:"relationships"`
	Rollups             int `json:"rollups,omitempty"`
	Workflows           int `json:"workflows"`
	NodeResources       int `json:"nodeResources,omitempty"`
	TaskResources       int `json:"taskResources,omitempty"`
	ReviewElements      int `json:"reviewElements,omitempty"`
	Forms               int `json:"forms"`
	Roles               int `json:"roles"`
	Modules             int `json:"modules"`
	TaskTemplates       int `json:"taskTemplates"`
	SharedViews         int `json:"sharedViews"`
	AutomationTemplates int `json:"automationTemplates,omitempty"`
}

type ProjectCreationPreview struct {
	SpaceID          string                       `json:"spaceId,omitempty"`
	TemplateID       string                       `json:"templateId,omitempty"`
	TemplateRevision int64                        `json:"templateRevision,omitempty"`
	TemplateParts    *[]string                    `json:"templateParts,omitempty"`
	Summary          TemplateConfigurationSummary `json:"summary"`
	Dependencies     ProjectCreationDependencies  `json:"dependencies"`
	Issues           []ConfigurationIssue         `json:"issues"`
	CanCreate        bool                         `json:"canCreate"`
	PreviewHash      string                       `json:"previewHash,omitempty"`
}

type ProjectCreationDependencies struct {
	PermissionGroups          []TenantPermissionGroupSummary      `json:"permissionGroups"`
	PermissionGroupBindings   []ProjectCreationGroupBinding       `json:"permissionGroupBindings,omitempty"`
	Roles                     []ProjectRoleDefinition             `json:"roles"`
	RoleDefaultBindingKeys    []string                            `json:"roleDefaultBindingKeys,omitempty"`
	BusinessLineRouting       *ProjectCreationBusinessLineRouting `json:"businessLineRouting,omitempty"`
	CrossSpaceFields          []ProjectCrossSpaceField            `json:"crossSpaceFields,omitempty"`
	CrossProjectDateRuleSlots []ProjectCrossProjectDateRuleSlot   `json:"crossProjectDateRuleSlots,omitempty"`
}

type ProjectCreationBusinessLineRouting struct {
	DirectoryRevision int64                           `json:"directoryRevision"`
	Bindings          []ProjectCreationRoutingBinding `json:"bindings"`
}

type ProjectCreationRoutingBinding struct {
	Key             string   `json:"key"`
	BusinessLineIDs []string `json:"businessLineIds"`
}

type ProjectCreationGroupBinding struct {
	SourceGroupID   string `json:"sourceGroupId"`
	SourceName      string `json:"sourceName"`
	SourceActive    bool   `json:"sourceActive"`
	SourceAvailable bool   `json:"sourceAvailable"`
	TargetGroupID   string `json:"targetGroupId"`
	TargetName      string `json:"targetName"`
	TargetActive    bool   `json:"targetActive"`
	TargetAvailable bool   `json:"targetAvailable"`
}

type TaskTemplate struct {
	ID               string                       `json:"id"`
	Name             string                       `json:"name"`
	ParentTypeID     string                       `json:"parentTypeId"`
	ParentWorkflowID string                       `json:"parentWorkflowId,omitempty"`
	Items            []TaskTemplateItem           `json:"items"`
	NodeDependencies []TaskTemplateNodeDependency `json:"nodeDependencies,omitempty"`
	ScheduleRules    []TaskTemplateScheduleRule   `json:"scheduleRules,omitempty"`
	DefaultOnCreate  bool                         `json:"defaultOnCreate,omitempty"`
	CreateCondition  *TaskTemplateCreateCondition `json:"createCondition,omitempty"`
}

type TaskTemplateNodeDependency struct {
	TaskItemID     string `json:"taskItemId"`
	NodeID         string `json:"nodeId"`
	Direction      string `json:"direction"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

type TaskTemplateCreateCondition struct {
	FieldID  string `json:"fieldId"`
	OptionID string `json:"optionId"`
	Priority int    `json:"priority"`
}

type TaskTemplateItem struct {
	ID                             string                     `json:"id"`
	Title                          string                     `json:"title"`
	ResourceID                     string                     `json:"resourceId,omitempty"`
	TypeID                         string                     `json:"typeId"`
	OwnerNodeID                    string                     `json:"ownerNodeId,omitempty"`
	Values                         map[string]json.RawMessage `json:"values,omitempty"`
	EstimateMinutes                *int                       `json:"estimateMinutes,omitempty"`
	DurationWorkdays               *int                       `json:"durationWorkdays,omitempty"`
	DependsOn                      []string                   `json:"dependsOn,omitempty"`
	ScheduleExcludedPredecessorIDs []string                   `json:"scheduleExcludedPredecessorIds,omitempty"`
	InputFieldIDs                  []string                   `json:"inputFieldIds,omitempty"`
	AssigneeRoleID                 string                     `json:"assigneeRoleId,omitempty"`
	WorkflowID                     string                     `json:"workflowId,omitempty"`
	InitialLinks                   []TaskTemplateInitialLink  `json:"initialLinks,omitempty"`
}

type TaskTemplateInitialLink struct {
	RelationID   string `json:"relationId"`
	Direction    string `json:"direction"`
	TargetItemID string `json:"targetItemId,omitempty"`
}

type TaskTemplateScheduleEndpoint struct {
	TaskItemID string `json:"taskItemId,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

type TaskTemplateScheduleRule struct {
	Source         TaskTemplateScheduleEndpoint `json:"source"`
	Target         TaskTemplateScheduleEndpoint `json:"target"`
	SourceDate     string                       `json:"sourceDate"`
	TargetDate     string                       `json:"targetDate"`
	OffsetWorkdays int                          `json:"offsetWorkdays"`
}

type WorkItemActionPolicy struct {
	Create       *WorkItemActionRule `json:"create,omitempty"`
	Update       *WorkItemActionRule `json:"update,omitempty"`
	BatchUpdate  *WorkItemActionRule `json:"batchUpdate,omitempty"`
	Export       *WorkItemActionRule `json:"export,omitempty"`
	Transition   *WorkItemActionRule `json:"transition,omitempty"`
	Archive      *WorkItemActionRule `json:"archive,omitempty"`
	Restore      *WorkItemActionRule `json:"restore,omitempty"`
	Delete       *WorkItemActionRule `json:"delete,omitempty"`
	Recover      *WorkItemActionRule `json:"recover,omitempty"`
	TeamWorkTime *WorkItemActionRule `json:"teamWorkTime,omitempty"`
	TeamWorkload *WorkItemActionRule `json:"teamWorkload,omitempty"`
}

type WorkItemActionRule struct {
	ProjectEditors bool     `json:"projectEditors,omitempty"`
	Creator        bool     `json:"creator,omitempty"`
	Assignees      bool     `json:"assignees,omitempty"`
	Applications   bool     `json:"applications,omitempty"`
	RoleIDs        []string `json:"roleIds,omitempty"`
	GroupIDs       []string `json:"groupIds,omitempty"`
}

type WorkItemOverallSchedule struct {
	DateRangeFieldID string   `json:"dateRangeFieldId"`
	EstimateFieldID  string   `json:"estimateFieldId"`
	RoleIDs          []string `json:"roleIds"`
}

// TerminationReason is one configured reason selectable when terminating a work item.
type TerminationReason struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled,omitempty"`
}

// SprintSettings marks a work item type as a sprint type and lists the relations
// linking items into sprints of this type.
type SprintSettings struct {
	ItemRelationIDs []string `json:"itemRelationIds"`
}

type WorkItemVisibilityRule struct {
	ID                  string                        `json:"id"`
	Name                string                        `json:"name"`
	Match               string                        `json:"match"`
	Conditions          []WorkItemVisibilityCondition `json:"conditions"`
	Participants        bool                          `json:"participants,omitempty"`
	GroupIDs            []string                      `json:"groupIds,omitempty"`
	RelatedParticipants []WorkItemRelatedParticipant  `json:"relatedParticipants,omitempty"`
	ManagersOf          []WorkItemManagerAudience     `json:"managersOf,omitempty"`
}

type WorkItemRelatedParticipant struct {
	RelationID string   `json:"relationId"`
	Direction  string   `json:"direction"`
	RoleIDs    []string `json:"roleIds,omitempty"`
}

type WorkItemManagerAudience struct {
	Source string `json:"source"`
	RoleID string `json:"roleId,omitempty"`
	Scope  string `json:"scope"`
}

type WorkItemVisibilityCondition struct {
	FieldID  string          `json:"fieldId"`
	Operator string          `json:"operator"`
	Value    json.RawMessage `json:"value,omitempty"`
}
