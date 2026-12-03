package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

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

// A definition version is a configuration revision that changed the definition: the project's
// first revision, copied from its template, and every publication of a definition draft.
const projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

// The expressions are static SQL supplied by callers.
func projectDefinitionRevisionSQL(tenantID, projectID, projectRevision string) string {
	return `COALESCE((SELECT revision FROM project_config_revisions
		WHERE (tenant_id, project_id) = (` + tenantID + `, ` + projectID + `)
		AND revision <= ` + projectRevision + ` AND ` + projectDefinitionVersionSQL + `
		ORDER BY revision DESC LIMIT 1), 0)`
}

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
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionRevisionSQL("$1", "$2", "$3"),
		tenantID, projectID, projectRevision).Scan(&revision)
	return revision, err
}

func projectDefinitionHistoryRevision(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (int64, error) {
	projectRevision, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return 0, err
	}
	return currentProjectDefinitionRevision(ctx, tx, actor.TenantID, projectID, projectRevision)
}

func (s *Store) ProjectDefinitionReleases(ctx context.Context, actor Principal, projectID string, beforeRevision int64, limit int) (ProjectDefinitionReleasePage, error) {
	if beforeRevision < 0 {
		return ProjectDefinitionReleasePage{}, invalid("invalid_revision", "请提供有效的项目定义版本号")
	}
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > 100 {
		return ProjectDefinitionReleasePage{}, invalid("invalid_limit", "每页项目定义版本数量须为 1 至 100")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionReleasePage{}, err
	}
	defer tx.Rollback()
	current, err := projectDefinitionHistoryRevision(ctx, tx, actor, projectID)
	if err != nil {
		return ProjectDefinitionReleasePage{}, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (ProjectDefinitionReleaseSummary, error) {
		var item ProjectDefinitionReleaseSummary
		err := row.Scan(&item.Revision, &item.DraftRevision, &item.BaseProjectRevision, &item.RestoredFromRevision,
			&item.PublishedAt, &item.WorkflowUpgradeState)
		item.PublishedAt = item.PublishedAt.UTC()
		item.IsCurrent = item.Revision == current
		return item, err
	}, `SELECT `+projectDefinitionReleaseSummaryColumns+` FROM project_config_revisions
		WHERE (tenant_id, project_id) = ($1, $2) AND `+projectDefinitionVersionSQL+` AND ($3::bigint = 0 OR revision < $3)
		ORDER BY revision DESC LIMIT $4`, actor.TenantID, projectID, beforeRevision, limit+1)
	if err != nil {
		return ProjectDefinitionReleasePage{}, err
	}
	page := ProjectDefinitionReleasePage{Items: items}
	if len(items) > limit {
		page.NextBeforeRevision = items[limit-1].Revision
		page.Items = items[:limit]
	}
	return page, tx.Commit()
}

func (s *Store) ProjectDefinitionRelease(ctx context.Context, actor Principal, projectID string, revision int64) (ProjectDefinitionRelease, error) {
	if revision < 1 {
		return ProjectDefinitionRelease{}, invalid("invalid_revision", "请提供有效的项目定义版本号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionRelease{}, err
	}
	defer tx.Rollback()
	current, err := projectDefinitionHistoryRevision(ctx, tx, actor, projectID)
	if err != nil {
		return ProjectDefinitionRelease{}, err
	}
	release, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID, projectID, revision, current)
	if err != nil {
		return ProjectDefinitionRelease{}, err
	}
	return release, tx.Commit()
}

func loadProjectDefinitionRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision, currentDefinitionRevision int64) (ProjectDefinitionRelease, error) {
	var release ProjectDefinitionRelease
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionReleaseSummaryColumns+`, definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3) AND `+projectDefinitionVersionSQL, tenantID, projectID, revision).
		Scan(&release.Revision, &release.DraftRevision, &release.BaseProjectRevision, &release.RestoredFromRevision,
			&release.PublishedAt, &release.WorkflowUpgradeState, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDefinitionRelease{}, missing("project_definition_release_not_found", "项目定义版本不存在或无法访问")
	}
	if err != nil {
		return ProjectDefinitionRelease{}, err
	}
	if err := json.Unmarshal(snapshot, &release.Configuration); err != nil {
		return ProjectDefinitionRelease{}, err
	}
	release.Configuration.Revision = release.Revision
	release.PublishedAt = release.PublishedAt.UTC()
	release.IsCurrent = release.Revision == currentDefinitionRevision
	return release, nil
}

func (s *Store) CompareProjectDefinitionReleases(ctx context.Context, actor Principal, projectID string, fromRevision, toRevision int64) (ProjectDefinitionReleaseComparison, error) {
	if fromRevision < 1 || toRevision < 1 {
		return ProjectDefinitionReleaseComparison{}, invalid("invalid_revision", "请提供两个有效的项目定义版本号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionReleaseComparison{}, err
	}
	defer tx.Rollback()
	if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return ProjectDefinitionReleaseComparison{}, err
	}
	previous, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID, projectID, fromRevision, 0)
	if err != nil {
		return ProjectDefinitionReleaseComparison{}, err
	}
	next, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID, projectID, toRevision, 0)
	if err != nil {
		return ProjectDefinitionReleaseComparison{}, err
	}
	changes, err := compareProjectDefinitionHistory(previous.Configuration, next.Configuration)
	if err != nil {
		return ProjectDefinitionReleaseComparison{}, err
	}
	return ProjectDefinitionReleaseComparison{FromRevision: fromRevision, ToRevision: toRevision, Changes: changes}, tx.Commit()
}

func compareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	changes, _, _ := diffProjectDefinitions(previous, next)
	result := make([]ProjectDefinitionReleaseChange, 0, len(changes))
	if len(changes) == 0 {
		return result, nil
	}
	oldCatalog := definitionComponentIndex(projectImportComponents(previous))
	newCatalog := definitionComponentIndex(projectImportComponents(next))
	for _, change := range changes {
		ref := ProjectTemplateImportReference{Kind: change.Kind, ID: change.ID}
		switch ref.Kind {
		case "node_resource":
			ref.Kind = projectDefinitionNodeResource
		case "task_resource":
			ref.Kind = projectDefinitionTaskResource
		case "review_element":
			ref.Kind = projectDefinitionReviewElement
		case "aggregate_field":
			ref.Kind = projectDefinitionAggregateField
		case "hierarchy_tree":
			ref.Kind = projectDefinitionHierarchyTree
		}
		item := ProjectDefinitionReleaseChange{ProjectDefinitionPublishChange: change}
		var err error
		if old, exists := oldCatalog[ref]; exists {
			item.Before, err = json.Marshal(old.Definition)
			if err != nil {
				return nil, err
			}
		}
		if updated, exists := newCatalog[ref]; exists {
			item.After, err = json.Marshal(updated.Definition)
			if err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, nil
}
