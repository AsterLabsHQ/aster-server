package importexport

import (
	"context"
	"database/sql"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
)

// ExecutionCollaborators carry authorization, work item creation, and event
// operations that remain in their owning contexts.
type ExecutionCollaborators struct {
	BindNotificationWriter             func(context.Context) context.Context
	LockTenantDirectory                func(context.Context, *sql.Tx, string) error
	ProjectWriteRevision               func(context.Context, *sql.Tx, importexportmodel.Actor, string) (int64, error)
	SharedProjectWriteRevision         func(context.Context, *sql.Tx, importexportmodel.Actor, string) (int64, error)
	AllowsSharedCreation               func(context.Context, *sql.Tx, importexportmodel.Actor, string, int64, string) (bool, error)
	LoadWriteAccess                    func(context.Context, *sql.Tx, importexportmodel.Actor, string) (importexportmodel.WriteProjectAccess, error)
	HasDateRuleDefaults                func(context.Context, *sql.Tx, importexportmodel.Actor, string) (bool, error)
	PrepareDateRulePlanner             func(context.Context, *sql.Tx, importexportmodel.Actor, string, int64, string) (importexportmodel.DateRulePlanner, error)
	LockDateRuleMember                 func(context.Context, *sql.Tx, importexportmodel.Actor) error
	LockCreationProjects               func(context.Context, *sql.Tx, importexportmodel.Actor, string, map[string]bool, []string, bool) (map[string]bool, error)
	SnapshotApplicationAuthorization   func(context.Context, *sql.Tx, importexportmodel.Actor, string) (importexportmodel.ApplicationAuthorization, error)
	BindApplicationDiscovery           func(context.Context, *sql.Tx, importexportmodel.Actor, QueuedAuthorization) (context.Context, error)
	LockApplicationInstallation        func(context.Context, *sql.Tx, importexportmodel.Actor) (LockedInstallation, error)
	RequireApplicationExecutionSession func(context.Context, string) error
	LockBatchErrorProjectScope         func(context.Context, *sql.Tx, string, string) (bool, error)
	AppendCompleted                    func(context.Context, *sql.Tx, importexportmodel.Actor, string, eventmodel.ImportFacts) error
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
