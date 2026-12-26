package model

import (
	"encoding/json"
	"time"
)

const (
	MaxRecordPresetsPerProject = 200
	MaxRecordPresetNameRunes   = 100
	MaxRecordPresetDescRunes   = 1000
)

// RecordPresetSummary is one preset entry returned by list operations without field values.
type RecordPresetSummary struct {
	ID          string    `json:"id"`
	TypeID      string    `json:"typeId"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Title       string    `json:"title,omitempty"`
	Revision    int64     `json:"revision"`
	CreatedBy   string    `json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RecordPreset is one stored set of starting values for new work items of a type.
type RecordPreset struct {
	ID          string                     `json:"id"`
	TypeID      string                     `json:"typeId"`
	Name        string                     `json:"name"`
	Description string                     `json:"description,omitempty"`
	Title       string                     `json:"title,omitempty"`
	Values      map[string]json.RawMessage `json:"values"`
	Revision    int64                      `json:"revision"`
	CreatedBy   string                     `json:"createdBy"`
	CreatedAt   time.Time                  `json:"createdAt"`
	UpdatedAt   time.Time                  `json:"updatedAt"`
}

// RecordPresetListQuery filters and paginates record presets in one project.
type RecordPresetListQuery struct {
	TypeID string
	Limit  int
	Cursor string
}

// RecordPresetPage is one cursor-paginated page of record preset summaries.
type RecordPresetPage struct {
	Items      []RecordPresetSummary `json:"items"`
	NextCursor string                `json:"nextCursor,omitempty"`
}

// CreateRecordPresetInput creates a preset either directly from values or from an existing work item.
type CreateRecordPresetInput struct {
	TypeID         string                     `json:"typeId,omitempty"`
	SourceRecordID string                     `json:"sourceRecordId,omitempty"`
	Name           string                     `json:"name"`
	Description    string                     `json:"description,omitempty"`
	Title          string                     `json:"title,omitempty"`
	Values         map[string]json.RawMessage `json:"values,omitempty"`
}

// UpdateRecordPresetInput modifies a preset under optimistic revision concurrency.
type UpdateRecordPresetInput struct {
	Revision    int64                      `json:"revision"`
	Name        *string                    `json:"name,omitempty"`
	Description *string                    `json:"description,omitempty"`
	Title       *string                    `json:"title,omitempty"`
	Values      map[string]json.RawMessage `json:"values,omitempty"`
}
