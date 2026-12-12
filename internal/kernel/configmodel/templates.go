package configmodel

import (
	"encoding/json"
	"time"
)

type ProjectTemplateCapturePreview struct {
	ProjectID                   string                      `json:"projectId"`
	SourceProjectConfigRevision int64                       `json:"sourceProjectConfigRevision"`
	PreviewHash                 string                      `json:"previewHash"`
	SpaceID                     string                      `json:"spaceId"`
	Configuration               ProjectConfig               `json:"configuration"`
	Definition                  *ProjectDefinition          `json:"definition,omitempty"`
	SharedViews                 []ProjectTemplateSharedView `json:"sharedViews"`
}

type ProjectTemplateImportInput struct {
	SourceTemplateID       string                           `json:"sourceTemplateId"`
	SourceTemplateRevision int64                            `json:"sourceTemplateRevision"`
	ExpectedDraftRevision  int64                            `json:"expectedDraftRevision"`
	Selections             []ProjectTemplateImportReference `json:"selections"`
	Renames                []ProjectTemplateImportRename    `json:"renames,omitempty"`
}

type ProjectTemplateImportPreview struct {
	SourceSpaceID          string                      `json:"sourceSpaceId"`
	SourceTemplateID       string                      `json:"sourceTemplateId"`
	SourceTemplateRevision int64                       `json:"sourceTemplateRevision"`
	ExpectedDraftRevision  int64                       `json:"expectedDraftRevision"`
	Items                  []ProjectTemplateImportItem `json:"items"`
	CanImport              bool                        `json:"canImport"`
	PreviewHash            string                      `json:"previewHash,omitempty"`
	ValidationIssue        *ConfigurationIssue         `json:"validationIssue,omitempty"`
}

type ProjectTemplateDraftSummary struct {
	Template
	DraftRevision               int64  `json:"draftRevision"`
	ProjectID                   string `json:"projectId,omitempty"`
	SourceProjectConfigRevision int64  `json:"sourceProjectConfigRevision,omitempty"`
}

type ProjectTemplateDraft struct {
	ProjectTemplateDraftSummary
	Configuration ProjectConfig               `json:"configuration"`
	Definition    *ProjectDefinition          `json:"definition,omitempty"`
	SharedViews   []ProjectTemplateSharedView `json:"sharedViews"`
}

type ProjectTemplateRelease struct {
	Template
	DraftRevision               int64                       `json:"draftRevision,omitempty"`
	AutoUpgradeUnfinished       bool                        `json:"autoUpgradeUnfinished,omitempty"`
	PublishedAt                 time.Time                   `json:"publishedAt,omitzero"`
	SourceProjectID             string                      `json:"sourceProjectId,omitempty"`
	SourceProjectConfigRevision int64                       `json:"sourceProjectConfigRevision,omitempty"`
	Configuration               ProjectConfig               `json:"configuration"`
	Definition                  *ProjectDefinition          `json:"definition,omitempty"`
	SharedViews                 []ProjectTemplateSharedView `json:"sharedViews"`
}

type PublishProjectTemplateDraftInput struct {
	DraftRevision         int64 `json:"draftRevision"`
	AutoUpgradeUnfinished bool  `json:"autoUpgradeUnfinished,omitempty"`
}

type SaveProjectTemplateDraftInput struct {
	DraftRevision       int64                        `json:"draftRevision"`
	Name                string                       `json:"name"`
	Description         string                       `json:"description,omitempty"`
	ProjectID           string                       `json:"projectId,omitempty"`
	CapturePreviewHash  string                       `json:"capturePreviewHash,omitempty"`
	Definition          *ProjectDefinition           `json:"definition,omitempty"`
	Modules             *[]Module                    `json:"modules,omitempty"`
	TaskTemplates       *[]TaskTemplate              `json:"taskTemplates,omitempty"`
	SharedViews         *[]ProjectTemplateSharedView `json:"sharedViews,omitempty"`
	AutomationTemplates *[]AutomationTemplate        `json:"automationTemplates,omitempty"`
	RecordNumberSeries  *[]RecordNumberSeries        `json:"recordNumberSeries,omitempty"`
}

type ProjectTemplatePublicationPreview struct {
	DraftRevision   int64                        `json:"draftRevision"`
	CanPublish      bool                         `json:"canPublish"`
	Issues          []TemplatePublicationIssue   `json:"issues"`
	IssuesTruncated bool                         `json:"issuesTruncated,omitempty"`
	Summary         TemplateConfigurationSummary `json:"summary"`
}

type TemplatePublicationIssue struct {
	Code     string                       `json:"code"`
	Message  string                       `json:"message"`
	Location *TemplatePublicationLocation `json:"location,omitempty"`
}

type TemplatePublicationLocation struct {
	Section          string `json:"section"`
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	ItemID           string `json:"itemId,omitempty"`
	ItemName         string `json:"itemName,omitempty"`
	WorkItemTypeID   string `json:"workItemTypeId,omitempty"`
	WorkItemTypeName string `json:"workItemTypeName,omitempty"`
}

type TemplateRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Description       string     `json:"description,omitempty"`
	SpaceID           string     `json:"spaceId,omitempty"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type TemplateRecycleBinPage struct {
	Items      []TemplateRecycleBinEntry `json:"items"`
	NextCursor string                    `json:"nextCursor,omitempty"`
}

type TemplateSimulationInput struct {
	DraftRevision               int64                      `json:"draftRevision"`
	TypeID                      string                     `json:"typeId"`
	WorkflowID                  string                     `json:"workflowId,omitempty"`
	BusinessLineID              string                     `json:"businessLineId,omitempty"`
	SkipBusinessLineDefault     bool                       `json:"skipBusinessLineDefault,omitempty"`
	Values                      map[string]json.RawMessage `json:"values,omitempty"`
	RoleAssignments             map[string][]string        `json:"roleAssignments,omitempty"`
	NodeAssignees               map[string][]string        `json:"nodeAssignees,omitempty"`
	NodeAssigneeBindings        map[string][]string        `json:"nodeAssigneeBindings,omitempty"`
	RoleAppearanceOverrides     map[string]bool            `json:"roleAppearanceOverrides,omitempty"`
	CompletedTaskDeliverableIDs []string                   `json:"completedTaskDeliverableIds,omitempty"`
	CompletedNodeDeliverableIDs map[string][]string        `json:"completedNodeDeliverableIds,omitempty"`
	// Trimmed elements stay detached when a new node attempt opens in the same workflow epoch.
	TrimmedNodeElementKeys map[string][]string `json:"trimmedNodeElementKeys,omitempty"`
	// Outcomes are keyed by binding. A node that aggregates elements can observe
	// its bound outcome even while the deliverable itself remains unfinished.
	TaskDeliverableOutcomes map[string]string            `json:"taskDeliverableOutcomes,omitempty"`
	NodeDeliverableOutcomes map[string]map[string]string `json:"nodeDeliverableOutcomes,omitempty"`
	Steps                   []TemplateSimulationStep     `json:"steps,omitempty"`
}

type TemplateSimulationStep struct {
	ActorID            string                     `json:"actorId"`
	Action             string                     `json:"action"`
	TargetStatusID     string                     `json:"targetStatusId,omitempty"`
	NodeID             string                     `json:"nodeId,omitempty"`
	TargetNodeID       string                     `json:"targetNodeId,omitempty"`
	Reason             string                     `json:"reason,omitempty"`
	Values             map[string]json.RawMessage `json:"values,omitempty"`
	WorkTimeRegistered bool                       `json:"workTimeRegistered,omitempty"`
	// Conclusion inputs mirror a real confirmation of a review node.
	ConclusionID        string `json:"conclusionId,omitempty"`
	Comment             string `json:"comment,omitempty"`
	OverallConclusionID string `json:"overallConclusionId,omitempty"`
}

type TemplateSimulationStepResult struct {
	Index    int                 `json:"index"`
	Status   string              `json:"status"`
	Accepted bool                `json:"accepted"`
	Archived bool                `json:"archived,omitempty"`
	Issue    *ConfigurationIssue `json:"issue,omitempty"`
}

type TemplateSimulationResult struct {
	DraftRevision   int64                          `json:"draftRevision"`
	TypeID          string                         `json:"typeId"`
	WorkflowID      string                         `json:"workflowId,omitempty"`
	BusinessLineID  string                         `json:"businessLineId,omitempty"`
	TaskTemplateID  string                         `json:"taskTemplateId,omitempty"`
	Mode            string                         `json:"mode"`
	Status          string                         `json:"status,omitempty"`
	Archived        bool                           `json:"archived,omitempty"`
	Statuses        []WorkflowStatus               `json:"statuses"`
	Values          map[string]json.RawMessage     `json:"values"`
	RoleAssignments map[string][]string            `json:"roleAssignments"`
	RoleDefinitions []ProjectRoleDefinition        `json:"roleDefinitions"`
	Transitions     []RecordFlowTransition         `json:"transitions"`
	NodeFlow        *RecordNodeFlow                `json:"nodeFlow,omitempty"`
	Steps           []TemplateSimulationStepResult `json:"steps"`
	CreationIssue   *ConfigurationIssue            `json:"creationIssue,omitempty"`
}

type ProjectTemplateUpgradeProject struct {
	ProjectID       string `json:"projectId"`
	Name            string `json:"name"`
	SourceRevision  int64  `json:"sourceRevision"`
	ProjectRevision int64  `json:"projectRevision"`
}

type ProjectTemplateUpgradeSelection struct {
	ProjectID   string            `json:"projectId"`
	Resolutions map[string]string `json:"resolutions,omitempty"`
}

type ProjectTemplateUpgradeInput struct {
	TemplateRevision int64                             `json:"templateRevision"`
	Projects         []ProjectTemplateUpgradeSelection `json:"projects"`
}

type ApplyProjectTemplateUpgradeInput struct {
	ProjectTemplateUpgradeInput
	PreviewHash         string `json:"previewHash"`
	PublishConflictFree bool   `json:"publishConflictFree,omitempty"`
}

type ProjectTemplateUpgradeResult struct {
	TemplateID       string                        `json:"templateId"`
	TemplateRevision int64                         `json:"templateRevision"`
	Projects         []ProjectTemplateUpgradeEntry `json:"projects"`
	PreviewHash      string                        `json:"previewHash,omitempty"`
}

type ProjectTemplateUpgradeEntry struct {
	ProjectID       string                         `json:"projectId"`
	SourceRevision  int64                          `json:"sourceRevision,omitempty"`
	ProjectRevision int64                          `json:"projectRevision,omitempty"`
	DraftRevision   int64                          `json:"draftRevision,omitempty"`
	Status          string                         `json:"status"`
	Changes         []ProjectTemplateUpgradeChange `json:"changes"`
	Issues          []ConfigurationIssue           `json:"issues"`
}

type ProjectTemplateUpgradeChange struct {
	ID         string   `json:"id"`
	Section    string   `json:"section"`
	ObjectID   string   `json:"objectId"`
	Name       string   `json:"name"`
	Action     string   `json:"action"`
	Resolution string   `json:"resolution,omitempty"`
	Protected  bool     `json:"protected,omitempty"`
	Fields     []string `json:"fields"`
}

type ProjectDefinitionTemplateUpgrade struct {
	TemplateID       string                         `json:"templateId"`
	TemplateRevision int64                          `json:"templateRevision"`
	Conflicts        []ProjectTemplateUpgradeChange `json:"conflicts"`
}

type TemplateViewSnapshot struct {
	ViewInput
	SourceID string `json:"sourceId,omitempty"`
}
