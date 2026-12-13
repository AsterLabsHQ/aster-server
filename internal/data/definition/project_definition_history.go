package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// A definition version is a configuration revision that changed the definition: the project's
// first revision, copied from its template, and every publication of a definition draft.
const projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

const currentProjectDefinitionRevisionSQL = `SELECT COALESCE((SELECT revision FROM project_config_revisions
	WHERE (tenant_id, project_id) = ($1, $2)
	AND revision <= $3 AND ` + projectDefinitionVersionSQL + `
	ORDER BY revision DESC LIMIT 1), 0)`

const projectDefinitionReleaseSummaryColumns = `revision, COALESCE(definition_draft_revision, 0), revision - 1,
	COALESCE(restored_from_revision, 0), published_at, COALESCE((SELECT job.state FROM project_workflow_upgrade_jobs job
		WHERE (job.tenant_id,job.project_id,job.definition_revision)
		=(project_config_revisions.tenant_id,project_config_revisions.project_id,project_config_revisions.revision)), '')`

// currentProjectDefinitionRevision returns the definition version a configuration revision runs on.
func currentProjectDefinitionRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, projectRevision int64) (int64, error) {
	if projectRevision == 0 {
		return 0, nil
	}
	var revision int64
	err := tx.QueryRowContext(ctx, currentProjectDefinitionRevisionSQL,
		tenantID, projectID, projectRevision).Scan(&revision)
	return revision, err
}

func projectDefinitionHistoryRevision(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string) (int64, error) {
	projectRevision, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return 0, err
	}
	return currentProjectDefinitionRevision(ctx, tx, actor.TenantID(), projectID, projectRevision)
}

func (s *Service) ProjectDefinitionReleases(ctx context.Context, actor definitionbiz.Actor, projectID string, beforeRevision int64, limit int) (definitionbiz.ProjectDefinitionReleasePage, error) {
	if beforeRevision < 0 {
		return definitionbiz.ProjectDefinitionReleasePage{}, invalid("invalid_revision", "请提供有效的项目定义版本号")
	}
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > 100 {
		return definitionbiz.ProjectDefinitionReleasePage{}, invalid("invalid_limit", "每页项目定义版本数量须为 1 至 100")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionReleasePage, error) {
		current, err := projectDefinitionHistoryRevision(ctx, tx, actor, projectID)
		if err != nil {
			return definitionbiz.ProjectDefinitionReleasePage{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+projectDefinitionReleaseSummaryColumns+` FROM project_config_revisions
			WHERE (tenant_id, project_id) = ($1, $2) AND `+projectDefinitionVersionSQL+` AND ($3::bigint = 0 OR revision < $3)
			ORDER BY revision DESC LIMIT $4`, actor.TenantID(), projectID, beforeRevision, limit+1)
		items, err := querySpaceRows(rows, err, func(row scanner) (ProjectDefinitionReleaseSummary, error) {
			var item ProjectDefinitionReleaseSummary
			err := row.Scan(&item.Revision, &item.DraftRevision, &item.BaseProjectRevision, &item.RestoredFromRevision,
				&item.PublishedAt, &item.WorkflowUpgradeState)
			item.PublishedAt = item.PublishedAt.UTC()
			item.IsCurrent = item.Revision == current
			return item, err
		})
		if err != nil {
			return definitionbiz.ProjectDefinitionReleasePage{}, err
		}
		page := definitionbiz.ProjectDefinitionReleasePage{Items: items}
		if len(items) > limit {
			page.NextBeforeRevision = items[limit-1].Revision
			page.Items = items[:limit]
		}
		return page, nil
	})
}

func (s *Service) ProjectDefinitionRelease(ctx context.Context, actor definitionbiz.Actor, projectID string, revision int64) (definitionbiz.ProjectDefinitionRelease, error) {
	if revision < 1 {
		return definitionbiz.ProjectDefinitionRelease{}, invalid("invalid_revision", "请提供有效的项目定义版本号")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionRelease, error) {
		current, err := projectDefinitionHistoryRevision(ctx, tx, actor, projectID)
		if err != nil {
			return definitionbiz.ProjectDefinitionRelease{}, err
		}
		return loadProjectDefinitionRelease(ctx, tx, actor.TenantID(), projectID, revision, current)
	})
}

func loadProjectDefinitionRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision, currentDefinitionRevision int64) (definitionbiz.ProjectDefinitionRelease, error) {
	var release definitionbiz.ProjectDefinitionRelease
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionReleaseSummaryColumns+`, definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3) AND `+projectDefinitionVersionSQL, tenantID, projectID, revision).
		Scan(&release.Revision, &release.DraftRevision, &release.BaseProjectRevision, &release.RestoredFromRevision,
			&release.PublishedAt, &release.WorkflowUpgradeState, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.ProjectDefinitionRelease{}, missing("project_definition_release_not_found", "项目定义版本不存在或无法访问")
	}
	if err != nil {
		return definitionbiz.ProjectDefinitionRelease{}, err
	}
	if err := json.Unmarshal(snapshot, &release.Configuration); err != nil {
		return definitionbiz.ProjectDefinitionRelease{}, err
	}
	release.Configuration.Revision = release.Revision
	release.PublishedAt = release.PublishedAt.UTC()
	release.IsCurrent = release.Revision == currentDefinitionRevision
	return release, nil
}

func (s *Service) CompareProjectDefinitionReleases(ctx context.Context, actor definitionbiz.Actor, projectID string, fromRevision, toRevision int64) (definitionbiz.ProjectDefinitionReleaseComparison, error) {
	if fromRevision < 1 || toRevision < 1 {
		return definitionbiz.ProjectDefinitionReleaseComparison{}, invalid("invalid_revision", "请提供两个有效的项目定义版本号")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionReleaseComparison, error) {
		if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false); err != nil {
			return definitionbiz.ProjectDefinitionReleaseComparison{}, err
		}
		previous, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID(), projectID, fromRevision, 0)
		if err != nil {
			return definitionbiz.ProjectDefinitionReleaseComparison{}, err
		}
		next, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID(), projectID, toRevision, 0)
		if err != nil {
			return definitionbiz.ProjectDefinitionReleaseComparison{}, err
		}
		changes, err := configengine.CompareProjectDefinitionHistory(previous.Configuration, next.Configuration)
		if err != nil {
			return definitionbiz.ProjectDefinitionReleaseComparison{}, err
		}
		return definitionbiz.ProjectDefinitionReleaseComparison{FromRevision: fromRevision, ToRevision: toRevision, Changes: changes}, nil
	})
}

func (s *Service) ProjectWorkflowUpgrade(ctx context.Context, actor definitionbiz.Actor, projectID string, revision int64,
	after string, limit int,
) (definitionbiz.ProjectWorkflowUpgradeStatus, error) {
	if revision <= 0 || limit < 1 || limit > 100 {
		return definitionbiz.ProjectWorkflowUpgradeStatus{}, invalid("invalid_workflow_upgrade_query", "请提供有效的发布版本和分页大小")
	}
	if after != "" {
		id, err := uuid.Parse(after)
		if err != nil || id.Version() != 7 || id.String() != after {
			return definitionbiz.ProjectWorkflowUpgradeStatus{}, invalid("invalid_workflow_upgrade_query", "请提供有效的工作项分页位置")
		}
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectWorkflowUpgradeStatus, error) {
		_, role, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
		if err != nil {
			return definitionbiz.ProjectWorkflowUpgradeStatus{}, err
		}
		status := definitionbiz.ProjectWorkflowUpgradeStatus{DefinitionRevision: revision, Items: []RecordWorkflowMigrationOutcome{}}
		err = tx.QueryRowContext(ctx, `SELECT state,COALESCE(error_code,'') FROM project_workflow_upgrade_jobs
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID(), projectID, revision).Scan(&status.State, &status.ErrorCode)
		if errors.Is(err, sql.ErrNoRows) {
			return status, missing("project_workflow_upgrade_not_found", "这个定义版本没有自动升级任务")
		}
		if err != nil {
			return status, err
		}
		scopeSQL := ` FROM project_workflow_upgrade_results outcome JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(outcome.tenant_id,outcome.project_id,outcome.record_id)
			WHERE (outcome.tenant_id,outcome.project_id,outcome.definition_revision)=($1,$2,$3)
			AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
		args := []any{actor.TenantID(), projectID, revision, actor.MemberID(), role == "admin"}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE outcome.status='upgraded'),
			count(*) FILTER (WHERE outcome.status='needs_confirmation'),
			count(*) FILTER (WHERE outcome.status='completed')`+scopeSQL, args...).
			Scan(&status.Upgraded, &status.NeedsConfirmation, &status.Completed); err != nil {
			return status, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT outcome.record_id,outcome.status,outcome.issues`+scopeSQL+
			` AND outcome.record_id>COALESCE(NULLIF($6,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)
			ORDER BY outcome.record_id LIMIT $7`, append(args, after, limit+1)...)
		items, err := querySpaceRows(rows, err, func(row scanner) (RecordWorkflowMigrationOutcome, error) {
			var item RecordWorkflowMigrationOutcome
			var issues []byte
			if err := row.Scan(&item.RecordID, &item.Status, &issues); err != nil {
				return item, err
			}
			return item, json.Unmarshal(issues, &item.Issues)
		})
		if err != nil {
			return status, err
		}
		if len(items) > limit {
			items = items[:limit]
			status.NextAfter = items[len(items)-1].RecordID
		}
		if len(items) > 0 {
			status.Items = items
		}
		return status, nil
	})
}
