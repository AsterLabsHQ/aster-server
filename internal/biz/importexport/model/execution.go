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
