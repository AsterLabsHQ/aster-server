package planning

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

// RecordPlanDraftDeliverables holds staged field and link deliverable edits in a plan draft.
type RecordPlanDraftDeliverables struct {
	Fields map[string]json.RawMessage       `json:"fields,omitempty"`
	Links  []RecordPlanDraftDeliverableLink `json:"links,omitempty"`
}

// RecordPlanDraftDeliverableLink holds one relation port's staged target IDs in a plan draft.
type RecordPlanDraftDeliverableLink struct {
	configmodel.ProjectPlanDeliverableRelation
	TargetIDs []string `json:"targetIds"`
}

// RecordPlanDraftEdit holds staged edits for one plan row in a shared plan draft.
type RecordPlanDraftEdit struct {
	RowID           string                       `json:"rowId"`
	Dates           *RecordPlanDraftDates        `json:"dates,omitempty"`
	Estimate        *RecordPlanDraftEstimate     `json:"estimate,omitempty"`
	PlannedDuration *RecordPlanPlannedDuration   `json:"plannedDuration,omitempty"`
	Assignees       *[]string                    `json:"assignees,omitempty"`
	Dependencies    *[]PlanActivityDependency    `json:"dependencies,omitempty"`
	Deliverables    *RecordPlanDraftDeliverables `json:"deliverables,omitempty"`
	Revert          []string                     `json:"revert,omitempty"`

	RebasedBase *RecordPlanDraftRebasedBase `json:"-"`
}

// RecordPlanDraft is the caller-scoped view of a work item's shared plan draft.
type RecordPlanDraft struct {
	Revision                RecordPlanDraftRevision `json:"revision"`
	CanEdit                 bool                    `json:"canEdit"`
	CanPublish              bool                    `json:"canPublish"`
	CanReset                bool                    `json:"canReset"`
	Changes                 []RecordPlanDraftEdit   `json:"changes"`
	DeliverableTargetTitles map[string]string       `json:"deliverableTargetTitles,omitempty"`
}

// SaveRecordPlanDraftInput stages or reverts row edits on a shared plan draft.
type SaveRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
	Changes  []RecordPlanDraftEdit   `json:"changes"`
}

// ResetRecordPlanDraftInput clears all staged cells of a shared plan draft.
type ResetRecordPlanDraftInput struct {
	Revision RecordPlanDraftRevision `json:"revision"`
}

// PreviewRecordPlanDraftInput previews publishing a shared plan draft.
type PreviewRecordPlanDraftInput struct {
	Revision  RecordPlanDraftRevision `json:"revision"`
	Direction string                  `json:"direction,omitempty"`
}

// PublishRecordPlanDraftInput publishes a previewed shared plan draft.
type PublishRecordPlanDraftInput struct {
	PreviewRecordPlanDraftInput
	PreviewHash    string                         `json:"previewHash"`
	CreateBaseline *CreateRecordPlanBaselineInput `json:"createBaseline,omitempty"`
}

// RecordPlanDraftDifference reports before/after detail edits in a draft preview.
type RecordPlanDraftDifference struct {
	Before RecordPlanDraftEdit `json:"before"`
	After  RecordPlanDraftEdit `json:"after"`
}

// RecordPlanDraftPreview reports calculated schedule and detail changes for a draft.
type RecordPlanDraftPreview struct {
	Revision RecordPlanDraftRevision     `json:"revision"`
	Changes  []RecordPlanDraftDifference `json:"changes,omitempty"`
	RecordPlanSchedulePreview
}

// RecordPlanDraftPublishResult reports the committed result of publishing a draft.
type RecordPlanDraftPublishResult struct {
	Revision RecordPlanDraftRevision    `json:"revision"`
	Baseline *RecordPlanBaselineSummary `json:"baseline,omitempty"`
	RecordPlanScheduleApplyResult
}

func (input PreviewRecordPlanDraftInput) Valid() bool {
	return input.Revision.Valid() && (input.Direction == "" || input.Direction == "forward" || input.Direction == "backward")
}

func InvalidRecordPlanDraft() error {
	return Invalid("invalid_record_plan_draft", "须提供有效的计划表草稿修订和活动修改")
}
