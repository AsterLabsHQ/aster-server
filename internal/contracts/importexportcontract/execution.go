package importexportcontract

import (
	"context"
	"database/sql"
)

// ExecutionCollaborators carry authorization, work item creation, and event
// operations that remain in their owning contexts.
type ExecutionCollaborators struct {
	BindNotificationWriter             func(context.Context) context.Context
	LockTenantDirectory                func(context.Context, *sql.Tx, string) error
	ProjectWriteRevision               func(context.Context, *sql.Tx, Actor, string) (int64, error)
	SharedProjectWriteRevision         func(context.Context, *sql.Tx, Actor, string) (int64, error)
	AllowsSharedCreation               func(context.Context, *sql.Tx, Actor, string, int64, string) (bool, error)
	LoadWriteAccess                    func(context.Context, *sql.Tx, Actor, string) (WriteProjectAccess, error)
	HasDateRuleDefaults                func(context.Context, *sql.Tx, Actor, string) (bool, error)
	PrepareDateRulePlanner             func(context.Context, *sql.Tx, Actor, string, int64, string) (DateRulePlanner, error)
	LockDateRuleMember                 func(context.Context, *sql.Tx, Actor) error
	LockCreationProjects               func(context.Context, *sql.Tx, Actor, string, map[string]bool, []string, bool) (map[string]bool, error)
	SnapshotApplicationAuthorization   func(context.Context, *sql.Tx, Actor, string) (ApplicationAuthorization, error)
	BindApplicationDiscovery           func(context.Context, *sql.Tx, Actor, QueuedAuthorization) (context.Context, error)
	LockApplicationInstallation        func(context.Context, *sql.Tx, Actor) (LockedInstallation, error)
	RequireApplicationExecutionSession func(context.Context, string) error
	LockBatchErrorProjectScope         func(context.Context, *sql.Tx, string, string) (bool, error)
	AppendCompleted                    func(context.Context, *sql.Tx, Actor, string, Completion) error
}

type WriteProjectAccess struct {
	ProjectAccess
	CreateRecord func(ctx context.Context, revision int64, importID string, input CreateRecordInput, plan DateRulePlan, lockedProjects map[string]bool) (string, error)
}

type DateRulePlan interface {
	ProjectIDs() []string
}

type DateRulePlanner func(context.Context, CreateRecordInput) DateRulePlan

type ApplicationAuthorization struct {
	Scopes  []string
	GrantID int64
}

// QueuedAuthorization is the durable actor and project grant snapshot from an
// import session. It does not confer authority by itself.
type QueuedAuthorization struct {
	ImportID       string
	ProjectID      string
	Status         string
	MemberID       string
	ApplicationID  string
	InstallationID string
	Queued         bool
	Scopes         []string
	GrantID        sql.NullInt64
}

// LockedInstallation admits a queued import only in the transaction where the
// installation is locked and only for the allowed modes of locked projects.
type LockedInstallation func(context.Context, *sql.Tx, QueuedAuthorization, map[string]bool) (context.Context, error)

type Completion struct {
	ImportID    string `json:"importId"`
	TypeID      string `json:"typeId"`
	Status      string `json:"status"`
	TotalRows   int    `json:"totalRows"`
	CreatedRows int    `json:"createdRows"`
	FailedRows  int    `json:"failedRows"`
	SkippedRows int    `json:"skippedRows"`
}
