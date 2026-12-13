package importexport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
)

const (
	importWorkItemsRead         = "work_items:read"
	importWorkItemsWrite        = "work_items:write"
	importInstallationScopesSQL = `SELECT to_jsonb(authorized_scopes) FROM application_installations
		WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL`
)

// Import execution is limited to one queued session, installation, transaction,
// and the concrete project rows the batch locked for their allowed modes.
type importInstallationProof struct {
	tx      *sql.Tx
	subject authz.Subject
	scopes  []string
	locked  bool
}

type importApplicationExecution struct {
	proof     importInstallationProof
	sessionID string
	projects  map[string]bool
	scopes    []string
}

func importApplicationTokenInvalid() error {
	return &errs.Error{Code: "invalid_token", Message: "应用访问令牌无效或已过期", Status: 401}
}

func loadImportInstallationProof(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, lock bool) (importInstallationProof, error) {
	if actor.Kind() != authz.Installation || actor.InstallationID() == "" ||
		actor.Bearer.TokenDigest() != [32]byte{} {
		return importInstallationProof{}, importApplicationTokenInvalid()
	}
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, importInstallationScopesSQL+` FOR UPDATE`, actor.TenantID(), actor.InstallationID(), actor.ApplicationID())
	} else {
		row = tx.QueryRowContext(ctx, importInstallationScopesSQL, actor.TenantID(), actor.InstallationID(), actor.ApplicationID())
	}
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return importInstallationProof{}, importApplicationTokenInvalid()
		}
		return importInstallationProof{}, err
	}
	var scopes []string
	if err := json.Unmarshal(raw, &scopes); err != nil {
		return importInstallationProof{}, err
	}
	return importInstallationProof{tx: tx, subject: actor.Subject, scopes: scopes, locked: lock}, nil
}

func (proof importInstallationProof) matches(tx *sql.Tx, subject authz.Subject, digest [32]byte) bool {
	return tx != nil && tx == proof.tx && digest == [32]byte{} && subject.Kind() == authz.Installation &&
		subject.InstallationID() != "" && subject == proof.subject
}

func bindImportApplicationExecution(ctx context.Context, tx *sql.Tx, queued importexporttx.QueuedAuthorization,
	actor importexportbiz.Actor, projects map[string]bool, proof importInstallationProof,
) (context.Context, error) {
	if importexporttx.ApplicationExecutionFrom(ctx) != nil || !proof.matches(tx, actor.Subject, actor.Bearer.TokenDigest()) ||
		queued.MemberID != "" || queued.ApplicationID != proof.subject.ApplicationID() ||
		queued.InstallationID != proof.subject.InstallationID() || queued.ImportID == "" || !queued.Queued ||
		(queued.Status != "pending" && queued.Status != "running") {
		return nil, importApplicationTokenInvalid()
	}
	grantID, err := recordImportApplicationGrantID(ctx, tx, actor, queued.ProjectID)
	if err != nil {
		return nil, err
	}
	if !queued.GrantID.Valid || queued.GrantID.Int64 != grantID {
		return nil, forbidden("record_import_authorization_changed", "导入所用的项目授权已变更，请重新提交导入")
	}
	if !projects[queued.ProjectID] {
		return nil, missing("project_not_found", "项目不存在或无法访问")
	}
	var scopes []string
	for _, scope := range []string{importWorkItemsRead, importWorkItemsWrite} {
		if slices.Contains(queued.Scopes, scope) && slices.Contains(proof.scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return importexporttx.WithApplicationExecution(ctx, &importApplicationExecution{
		proof: proof, sessionID: queued.ImportID, projects: maps.Clone(projects), scopes: scopes,
	}), nil
}

// SnapshotApplicationAuthorizationTx records the live scopes and the exact
// project grant identity for a newly queued application import.
func SnapshotApplicationAuthorizationTx(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, projectID string,
	liveScopes func(context.Context, *sql.Tx, importexportbiz.Actor) ([]string, error),
) (importexportmodel.ApplicationAuthorization, error) {
	scopes, err := liveScopes(ctx, tx, actor)
	if err != nil {
		return importexportmodel.ApplicationAuthorization{}, err
	}
	grantID, err := recordImportApplicationGrantID(ctx, tx, actor, projectID)
	if err != nil {
		return importexportmodel.ApplicationAuthorization{}, err
	}
	return importexportmodel.ApplicationAuthorization{Scopes: scopes, GrantID: grantID}, nil
}

// BindApplicationDiscoveryTx admits read-only discovery of currently granted projects.
func BindApplicationDiscoveryTx(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, queued importexporttx.QueuedAuthorization) (context.Context, error) {
	proof, err := loadImportInstallationProof(ctx, tx, actor, false)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT project_id FROM application_project_grants
		WHERE (tenant_id, installation_id) = ($1, $2)`, actor.TenantID(), actor.InstallationID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := make(map[string]bool)
	for rows.Next() {
		var projectID string
		if err := rows.Scan(&projectID); err != nil {
			return nil, err
		}
		projects[projectID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return bindImportApplicationExecution(ctx, tx, queued, actor, projects, proof)
}

// LockApplicationInstallationTx takes the installation lock before the worker
// locks the import session, then permits only the queued authority.
func LockApplicationInstallationTx(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor) (importexporttx.LockedInstallation, error) {
	proof, err := loadImportInstallationProof(ctx, tx, actor, true)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx *sql.Tx, queued importexporttx.QueuedAuthorization, projects map[string]bool) (context.Context, error) {
		return bindImportApplicationExecution(ctx, tx, queued, actor, projects, proof)
	}, nil
}

func RequireApplicationExecutionSession(ctx context.Context, sessionID string) error {
	if execution := importexporttx.ApplicationExecutionFrom(ctx); execution != nil && execution.SessionID() != sessionID {
		return importApplicationTokenInvalid()
	}
	return nil
}

func LockBatchErrorProjectScopeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active(tenant_id, id) FROM projects
		WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, projectID).Scan(&active)
	return active, err
}

func (execution *importApplicationExecution) SessionID() string {
	return execution.sessionID
}

func (execution *importApplicationExecution) RequireInstallation(tx *sql.Tx, subject authz.Subject, digest [32]byte, scope string, lock bool) error {
	if !execution.proof.matches(tx, subject, digest) || (lock && !execution.proof.locked) {
		return importApplicationTokenInvalid()
	}
	if scope != "" && !slices.Contains(execution.scopes, scope) {
		return forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	return nil
}

func (execution *importApplicationExecution) RequireProject(tx *sql.Tx, subject authz.Subject, digest [32]byte, projectID string, write bool) error {
	if err := execution.RequireInstallation(tx, subject, digest, "", write); err != nil {
		return err
	}
	canWrite, admitted := execution.projects[projectID]
	if !admitted || (write && !canWrite) {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return nil
}

func recordImportApplicationGrantID(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, projectID string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id, installation_id, project_id) = ($1, $2, $3)`,
		actor.TenantID(), actor.InstallationID(), projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	return id, err
}
