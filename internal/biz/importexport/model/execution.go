package model

import "context"

type WriteProjectAccess struct {
	ProjectAccess
	CreateWorkItem func(ctx context.Context, revision int64, importID string, input CreateRecordInput, plan DateRulePlan, lockedProjects map[string]bool) (string, error)
}

type DateRulePlan interface {
	ProjectIDs() []string
}

type DateRulePlanner func(context.Context, CreateRecordInput) DateRulePlan

type ApplicationAuthorization struct {
	Scopes  []string
	GrantID int64
}

type Completion struct {
	ImportID      string `json:"importId"`
	Mode          string `json:"mode"`
	TypeID        string `json:"typeId"`
	Status        string `json:"status"`
	TotalRows     int    `json:"totalRows"`
	CreatedRows   int    `json:"createdRows"`
	UpdatedRows   int    `json:"updatedRows"`
	UnchangedRows int    `json:"unchangedRows"`
	FailedRows    int    `json:"failedRows"`
	SkippedRows   int    `json:"skippedRows"`
}
