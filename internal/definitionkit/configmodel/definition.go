package configmodel

import (
	"encoding/json"
	"time"
)

type ProjectBusinessLineForm struct {
	CreateMode        string                `json:"createMode"`
	RequiredWhen      *ProjectFormCondition `json:"requiredWhen,omitempty"`
	DefaultRoutingKey string                `json:"defaultRoutingKey,omitempty"`
}

type ProjectCrossProjectDateRulePreset struct {
	ID             string `json:"id"`
	PeerKey        string `json:"peerKey"`
	NodeID         string `json:"nodeId"`
	Direction      string `json:"direction"`
	SourceDate     string `json:"sourceDate"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

type ProjectDefinitionDraft struct {
	ProjectID            string                            `json:"projectId"`
	Revision             int64                             `json:"revision"`
	BaseProjectRevision  int64                             `json:"baseProjectRevision"`
	RestoredFromRevision int64                             `json:"restoredFromRevision,omitempty"`
	Configuration        ProjectDefinition                 `json:"configuration"`
	TemplateUpgrade      *ProjectDefinitionTemplateUpgrade `json:"templateUpgrade,omitempty"`
}

type SaveProjectDefinitionDraftInput struct {
	Revision            int64             `json:"revision"`
	BaseProjectRevision int64             `json:"baseProjectRevision"`
	Configuration       ProjectDefinition `json:"configuration"`
}

type PublishProjectDefinitionDraftInput struct {
	Revision              int64  `json:"revision"`
	BaseProjectRevision   int64  `json:"baseProjectRevision"`
	PreviewHash           string `json:"previewHash,omitempty"`
	AutoUpgradeUnfinished bool   `json:"autoUpgradeUnfinished,omitempty"`
}

type ProjectDefinitionReleaseSummary struct {
	Revision             int64     `json:"revision"`
	DraftRevision        int64     `json:"draftRevision,omitempty"`
	BaseProjectRevision  int64     `json:"baseProjectRevision,omitempty"`
	RestoredFromRevision int64     `json:"restoredFromRevision,omitempty"`
	PublishedAt          time.Time `json:"publishedAt"`
	IsCurrent            bool      `json:"isCurrent"`
	WorkflowUpgradeState string    `json:"workflowUpgradeState,omitempty"`
}

type ProjectDefinitionReleasePage struct {
	Items              []ProjectDefinitionReleaseSummary `json:"items"`
	NextBeforeRevision int64                             `json:"nextBeforeRevision,omitempty"`
}

type ProjectDefinitionRelease struct {
	ProjectDefinitionReleaseSummary
	Configuration ProjectDefinition `json:"configuration"`
}

type ProjectDefinitionReleaseChange struct {
	ProjectDefinitionPublishChange
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

type ProjectDefinitionReleaseComparison struct {
	FromRevision int64                            `json:"fromRevision"`
	ToRevision   int64                            `json:"toRevision"`
	Changes      []ProjectDefinitionReleaseChange `json:"changes"`
}

type ProjectDefinitionPublishChange struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
}

type ProjectDefinitionPublishTypeImpact struct {
	TypeID              string `json:"typeId"`
	ActiveRecordCount   int64  `json:"activeRecordCount"`
	ArchivedRecordCount int64  `json:"archivedRecordCount"`
}

type ProjectTemplateImportReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type ProjectTemplateImportRename struct {
	ProjectTemplateImportReference
	TargetKey  string `json:"targetKey,omitempty"`
	TargetName string `json:"targetName"`
}

type ProjectTemplateImportItem struct {
	ProjectTemplateImportReference
	Key            string                           `json:"key,omitempty"`
	Name           string                           `json:"name"`
	TargetID       string                           `json:"targetId"`
	TargetKey      string                           `json:"targetKey,omitempty"`
	TargetName     string                           `json:"targetName"`
	Selected       bool                             `json:"selected"`
	Action         string                           `json:"action"`
	ConflictReason string                           `json:"conflictReason,omitempty"`
	Dependencies   []ProjectTemplateImportReference `json:"dependencies"`
}

type ProjectDefinition struct {
	Revision        int64                            `json:"revision"`
	Types           []ProjectWorkItemType            `json:"types"`
	Fields          []ProjectField                   `json:"fields"`
	Roles           []ProjectRoleDefinition          `json:"roles"`
	Relations       []Relation                       `json:"relations"`
	HierarchyTrees  []ProjectHierarchyTree           `json:"hierarchyTrees,omitempty"`
	Workflows       []ProjectWorkflow                `json:"workflows"`
	Forms           []ProjectForm                    `json:"forms"`
	Rollups         []ProjectRollup                  `json:"rollups,omitempty"`
	AggregateFields []ProjectAggregateField          `json:"aggregateFields,omitempty"`
	NodeResources   []ProjectNodeResource            `json:"nodeResources,omitempty"`
	TaskResources   []ProjectTaskResource            `json:"taskResources,omitempty"`
	ReviewElements  []ProjectReviewElementDefinition `json:"reviewElements,omitempty"`
}

// MediaFieldPolicy is the access-only portion of a field binding. Media
// versions have neither a configurable field ID nor a default value.
type MediaFieldPolicy struct {
	ReadRoleIDs   []string `json:"readRoleIds,omitempty"`
	WriteRoleIDs  []string `json:"writeRoleIds,omitempty"`
	ReadGroupIDs  []string `json:"readGroupIds,omitempty"`
	WriteGroupIDs []string `json:"writeGroupIds,omitempty"`
}

type ProjectWorkItemType struct {
	VersionedMedia               bool                               `json:"versionedMedia,omitempty"`
	MediaFieldPolicy             *MediaFieldPolicy                  `json:"mediaFieldPolicy,omitempty"`
	ID                           string                             `json:"id"`
	Key                          string                             `json:"key"`
	Name                         string                             `json:"name"`
	IsTask                       bool                               `json:"isTask,omitempty"`
	Disabled                     bool                               `json:"disabled,omitempty"`
	WorkTimeTracking             string                             `json:"workTimeTracking,omitempty"`
	OverallSchedule              *WorkItemOverallSchedule           `json:"overallSchedule,omitempty"`
	Visibility                   string                             `json:"visibility,omitempty"`
	ReadGroupIDs                 []string                           `json:"readGroupIds,omitempty"`
	VisibilityRules              []WorkItemVisibilityRule           `json:"visibilityRules,omitempty"`
	ActionPolicy                 *WorkItemActionPolicy              `json:"actionPolicy,omitempty"`
	FieldBindings                []ProjectFieldBinding              `json:"fieldBindings"`
	RoleIDs                      []string                           `json:"roleIds"`
	WorkflowIDs                  []string                           `json:"workflowIds"`
	DefaultWorkflowID            string                             `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules       []WorkflowSelectionRule            `json:"workflowSelectionRules,omitempty"`
	RoleDefaultRules             []RoleDefaultRule                  `json:"roleDefaultRules,omitempty"`
	RoleDefaultBusinessLineModes map[string]string                  `json:"roleDefaultBusinessLineModes,omitempty"`
	RoleAppearancePolicies       map[string]RoleAppearancePolicy    `json:"roleAppearancePolicies,omitempty"`
	CrossSpaceFields             []ProjectCrossSpaceFieldDefinition `json:"crossSpaceFields,omitempty"`
	PlanDeliverables             *ProjectPlanDeliverables           `json:"planDeliverables,omitempty"`
	BusinessLineForm             *ProjectBusinessLineForm           `json:"businessLineForm,omitempty"`
	CreateFormID                 string                             `json:"createFormId,omitempty"`
	DetailFormID                 string                             `json:"detailFormId,omitempty"`
	DetailFormVariants           []ProjectDetailFormVariant         `json:"detailFormVariants,omitempty"`
	DetailMetricCharts           []ProjectDetailMetricChart         `json:"detailMetricCharts,omitempty"`
	Baseline                     *ProjectWorkItemBaselinePolicy     `json:"baseline,omitempty"`
}

type ProjectWorkItemBaselinePolicy struct {
	Enabled       bool     `json:"enabled"`
	EditorRoleIDs []string `json:"editorRoleIds,omitempty"`
}

type ProjectDetailFormVariant struct {
	FormID          string   `json:"formId"`
	RoleIDs         []string `json:"roleIds,omitempty"`
	BusinessLineKey string   `json:"businessLineKey,omitempty"`
}

type ProjectFieldBinding struct {
	FieldID       string          `json:"fieldId"`
	Required      bool            `json:"required,omitempty"`
	DefaultValue  json.RawMessage `json:"defaultValue,omitempty"`
	ReadRoleIDs   []string        `json:"readRoleIds,omitempty"`
	WriteRoleIDs  []string        `json:"writeRoleIds,omitempty"`
	ReadGroupIDs  []string        `json:"readGroupIds,omitempty"`
	WriteGroupIDs []string        `json:"writeGroupIds,omitempty"`
}

type ProjectField struct {
	ID             string               `json:"id"`
	Key            string               `json:"key"`
	Name           string               `json:"name"`
	HelpText       string               `json:"helpText,omitempty"`
	HelpLinks      []FieldHelpLink      `json:"helpLinks,omitempty"`
	Kind           string               `json:"kind"`
	Options        []Option             `json:"options,omitempty"`
	Children       []CompoundFieldChild `json:"children,omitempty"`
	CompoundLayout string               `json:"compoundLayout,omitempty"`
	Formula        *FormulaDefinition   `json:"formula,omitempty"`
}

type ProjectRoleDefinition struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Name     string `json:"name"`
	Multiple bool   `json:"multiple,omitempty"`
}

type ProjectWorkflow struct {
	ID              string                      `json:"id"`
	Key             string                      `json:"key"`
	Name            string                      `json:"name"`
	InitialStatusID string                      `json:"initialStatusId"`
	Statuses        []WorkflowStatus            `json:"statuses"`
	Transitions     []ProjectWorkflowTransition `json:"transitions"`
	NodeFlow        *ProjectNodeFlow            `json:"nodeFlow,omitempty"`
}

type ProjectWorkflowTransition struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	RoleIDs []string `json:"roleIds,omitempty"`
	FormID  string   `json:"formId,omitempty"`
}

type ProjectForm struct {
	ID              string               `json:"id"`
	Key             string               `json:"key"`
	Name            string               `json:"name"`
	TypeID          string               `json:"typeId"`
	Context         string               `json:"context"`
	Fields          []ProjectFormField   `json:"fields"`
	RequiredRoleIDs []string             `json:"requiredRoleIds,omitempty"`
	DetailLayout    *ProjectDetailLayout `json:"detailLayout,omitempty"`
}

type ProjectDetailLayout struct {
	Tabs []ProjectDetailLayoutTab `json:"tabs"`
}

type ProjectDetailLayoutTab struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Groups       []ProjectDetailLayoutGroup `json:"groups"`
	RelatedViews []ProjectDetailRelatedView `json:"relatedViews,omitempty"`
}

type ProjectDetailRelatedView struct {
	ID                string                           `json:"id"`
	Name              string                           `json:"name"`
	Mode              string                           `json:"mode,omitempty"`
	Tree              *ProjectTreeViewSettings         `json:"tree,omitempty"`
	NameTemplate      []ProjectRelatedViewNamePart     `json:"nameTemplate,omitempty"`
	Sources           []ProjectDetailRelatedViewSource `json:"sources,omitempty"`
	Columns           []ProjectRelatedViewColumn       `json:"columns,omitempty"`
	DefaultOperations *RecordRelatedViewOperations     `json:"defaultOperations,omitempty"`
	Collaborators     *ProjectRelatedViewCollaborators `json:"collaborators,omitempty"`
}

type ProjectRelatedViewNamePart struct {
	Text        string `json:"text,omitempty"`
	RecordTitle bool   `json:"recordTitle,omitempty"`
	FieldID     string `json:"fieldId,omitempty"`
}

type ProjectRelatedViewCollaborators struct {
	AnyMember bool     `json:"anyMember,omitempty"`
	Creator   bool     `json:"creator,omitempty"`
	RoleIDs   []string `json:"roleIds,omitempty"`
}

type ProjectDetailRelatedViewSource struct {
	ID                string                       `json:"id"`
	Name              string                       `json:"name"`
	TypeID            string                       `json:"typeId,omitempty"`
	RelationID        string                       `json:"relationId,omitempty"`
	Direction         string                       `json:"direction,omitempty"`
	CrossSpaceFieldID string                       `json:"crossSpaceFieldId,omitempty"`
	WorkflowIDs       []string                     `json:"workflowIds,omitempty"`
	Filter            *RecordQueryFilter           `json:"filter,omitempty"`
	CrossSpaceFilter  *CrossSpaceRelatedViewFilter `json:"crossSpaceFilter,omitempty"`
}

type ProjectRelatedViewColumn struct {
	Kind             string                            `json:"kind"`
	AggregateFieldID string                            `json:"aggregateFieldId,omitempty"`
	ID               string                            `json:"id,omitempty"`
	Name             string                            `json:"name,omitempty"`
	FieldKind        string                            `json:"fieldKind,omitempty"`
	Mappings         []ProjectRelatedViewColumnMapping `json:"mappings,omitempty"`
}

type ProjectRelatedViewColumnMapping struct {
	SourceID string `json:"sourceId"`
	FieldID  string `json:"fieldId,omitempty"`
	FieldKey string `json:"fieldKey,omitempty"`
}

type ProjectAggregateField struct {
	ID        string                         `json:"id"`
	Key       string                         `json:"key"`
	Name      string                         `json:"name"`
	FieldKind string                         `json:"fieldKind"`
	Mappings  []ProjectAggregateFieldMapping `json:"mappings"`
}

type ProjectAggregateFieldMapping struct {
	TypeID            string `json:"typeId,omitempty"`
	FieldID           string `json:"fieldId,omitempty"`
	AnchorTypeID      string `json:"anchorTypeId,omitempty"`
	CrossSpaceFieldID string `json:"crossSpaceFieldId,omitempty"`
	FieldKey          string `json:"fieldKey,omitempty"`
}

type ProjectDetailLayoutGroup struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	FieldIDs []string `json:"fieldIds"`
}

type ProjectFormField struct {
	FieldID      string                `json:"fieldId"`
	Required     bool                  `json:"required,omitempty"`
	RequiredWhen *ProjectFormCondition `json:"requiredWhen,omitempty"`
}

type ProjectFormCondition struct {
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

type PreviewProjectDefinitionDraftInput struct {
	Revision              int64 `json:"revision"`
	BaseProjectRevision   int64 `json:"baseProjectRevision"`
	AutoUpgradeUnfinished bool  `json:"autoUpgradeUnfinished,omitempty"`
}

type ProjectDefinitionPublishPreview struct {
	ProjectID             string                               `json:"projectId"`
	DraftRevision         int64                                `json:"draftRevision"`
	BaseProjectRevision   int64                                `json:"baseProjectRevision"`
	RestoredFromRevision  int64                                `json:"restoredFromRevision,omitempty"`
	CanPublish            bool                                 `json:"canPublish"`
	Changes               []ProjectDefinitionPublishChange     `json:"changes"`
	AffectedTypes         []ProjectDefinitionPublishTypeImpact `json:"affectedTypes"`
	Issues                []ProjectDefinitionPublishIssue      `json:"issues"`
	IssuesTruncated       bool                                 `json:"issuesTruncated,omitempty"`
	PreviewHash           string                               `json:"previewHash,omitempty"`
	WorkflowUpgrade       *ProjectWorkflowUpgradeCounts        `json:"workflowUpgrade,omitempty"`
	AutoUpgradeUnfinished bool                                 `json:"autoUpgradeUnfinished,omitempty"`
	TemplateUpgrade       *ProjectDefinitionTemplateUpgrade    `json:"templateUpgrade,omitempty"`
	UpgradeSnapshot       json.RawMessage                      `json:"-"`
}

type RestoreProjectDefinitionDraftInput struct {
	Revision            int64 `json:"revision"`
	BaseProjectRevision int64 `json:"baseProjectRevision"`
}

type ProjectDefinitionSimulationInput struct {
	TemplateSimulationInput
	BaseProjectRevision int64               `json:"baseProjectRevision"`
	RoleDefaultBindings map[string][]string `json:"roleDefaultBindings,omitempty"`
}

type ProjectDefinitionSimulationResult struct {
	TemplateSimulationResult
	ProjectID            string `json:"projectId"`
	BaseProjectRevision  int64  `json:"baseProjectRevision"`
	RoleDefaultsRevision int64  `json:"roleDefaultsRevision"`
	RestoredFromRevision int64  `json:"restoredFromRevision,omitempty"`
}

type ConfigurationIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ProjectDetailMetricChart struct {
	Key        string                    `json:"key"`
	Name       string                    `json:"name"`
	Source     ProjectDetailMetricSource `json:"source"`
	Query      PanoramaMetricQueryInput  `json:"query"`
	Display    MetricChartDisplay        `json:"display"`
	UpdateMode string                    `json:"updateMode,omitempty"`
}

type ProjectDetailMetricSource struct {
	Kind       string `json:"kind"`
	TypeID     string `json:"typeId,omitempty"`
	RelationID string `json:"relationId,omitempty"`
	Direction  string `json:"direction,omitempty"`
	WorkflowID string `json:"workflowId,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

type ProjectHierarchyTree struct {
	ID         string                      `json:"id"`
	Name       string                      `json:"name"`
	RootTypeID string                      `json:"rootTypeId"`
	Levels     []ProjectHierarchyTreeLevel `json:"levels"`
}

type ProjectHierarchyTreeLevel struct {
	Kind       string `json:"kind"`
	TypeID     string `json:"typeId"`
	RelationID string `json:"relationId,omitempty"`
}

type ProjectPlanDeliverables struct {
	FieldIDs  []string                           `json:"fieldIds,omitempty"`
	Relations []ProjectPlanDeliverableRelation   `json:"relations,omitempty"`
	Generate  []ProjectPlanDeliverableGeneration `json:"generate,omitempty"`
}

type ProjectPlanDeliverableRelation struct {
	RelationID string `json:"relationId"`
	Direction  string `json:"direction"`
}

type ProjectPlanDeliverableGeneration struct {
	ID                string `json:"id"`
	TargetTypeID      string `json:"targetTypeId,omitempty"`
	WorkflowID        string `json:"workflowId,omitempty"`
	Title             string `json:"title,omitempty"`
	RequireCompletion bool   `json:"requireCompletion,omitempty"`
	// Values prefill the generated work item, as a review element carries its checklist.
	Values map[string]json.RawMessage `json:"values,omitempty"`
	// Conditions on the source work item's values decide, when it is created, whether this
	// deliverable is generated. Every condition must match.
	Conditions []ProjectNodeCondition `json:"conditions,omitempty"`
	// ConclusionNodeID names the node of the deliverable's workflow whose current overall conclusion
	// is the deliverable's conclusion, so parallel or repeated reviews cannot make it ambiguous.
	ConclusionNodeID string `json:"conclusionNodeId,omitempty"`
	// RequireConclusion also gates completion on that conclusion: not_failed accepts passed or
	// neutral, passed accepts only passed.
	RequireConclusion string `json:"requireConclusion,omitempty"`
	// Authored references supply only ID, ElementKey, and Overrides. Expanded entries
	// keep ElementKey and inherit Trimmable for generation and gate history.
	ElementKey string                         `json:"elementKey,omitempty"`
	Overrides  *ProjectReviewElementOverrides `json:"overrides,omitempty"`
	Trimmable  bool                           `json:"trimmable,omitempty"`
}

type ProjectReviewElementDefinition struct {
	Key               string                     `json:"key"`
	TargetTypeID      string                     `json:"targetTypeId"`
	WorkflowID        string                     `json:"workflowId,omitempty"`
	Title             string                     `json:"title"`
	RequireCompletion bool                       `json:"requireCompletion,omitempty"`
	Values            map[string]json.RawMessage `json:"values,omitempty"`
	Conditions        []ProjectNodeCondition     `json:"conditions,omitempty"`
	ConclusionNodeID  string                     `json:"conclusionNodeId,omitempty"`
	RequireConclusion string                     `json:"requireConclusion,omitempty"`
	Trimmable         bool                       `json:"trimmable,omitempty"`
}

type ProjectReviewElementOverrides struct {
	Conditions        *[]ProjectNodeCondition `json:"conditions,omitempty"`
	RequireCompletion *bool                   `json:"requireCompletion,omitempty"`
}

type ProjectRollup struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	SourceTypeID string             `json:"sourceTypeId"`
	Path         []ProjectRollupHop `json:"path"`
	Operation    string             `json:"operation"`
	FieldID      string             `json:"fieldId,omitempty"`
}

type ProjectRollupHop struct {
	Kind        string   `json:"kind,omitempty"`
	RelationID  string   `json:"relationId,omitempty"`
	RelationIDs []string `json:"relationIds,omitempty"`
	Direction   string   `json:"direction,omitempty"`
	TypeID      string   `json:"typeId,omitempty"`
}

type ProjectWorkflowUpgradeCounts struct {
	Eligible          int64 `json:"eligible"`
	NeedsConfirmation int64 `json:"needsConfirmation"`
	Completed         int64 `json:"completed"`
}

type ProjectWorkflowUpgradeStatus struct {
	DefinitionRevision int64                            `json:"definitionRevision"`
	State              string                           `json:"state"`
	ErrorCode          string                           `json:"errorCode,omitempty"`
	Upgraded           int64                            `json:"upgraded"`
	NeedsConfirmation  int64                            `json:"needsConfirmation"`
	Completed          int64                            `json:"completed"`
	Items              []RecordWorkflowMigrationOutcome `json:"items"`
	NextAfter          string                           `json:"nextAfter,omitempty"`
}

type ProjectPlanDraftPermissions struct {
	EditRoleIDs    []string `json:"editRoleIds,omitempty"`
	PublishRoleIDs []string `json:"publishRoleIds,omitempty"`
}

type RecordWorkflowMigrationOutcome struct {
	RecordID string               `json:"recordId"`
	Status   string               `json:"status"`
	Issues   []ConfigurationIssue `json:"issues"`
}
