package search

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const searchReindexBatchSize = 250

// ReindexResult reports the counts reconstructed during a search reindex run.
type ReindexResult struct {
	Projects int
	Records  int
	Catalog  int
}

type searchReindexProject struct {
	tenantID string
	id       string
}

type reindexCatalogSource uint8

const (
	reindexProjectViews reindexCatalogSource = iota
	reindexProjectDashboards
	reindexProjectCharts
	reindexSpaceViews
	reindexSpaceDashboards
	reindexSpaceCharts
)

func (source reindexCatalogSource) objectKind() string {
	switch source {
	case reindexProjectViews, reindexSpaceViews:
		return "view"
	case reindexProjectDashboards, reindexSpaceDashboards:
		return "dashboard"
	case reindexProjectCharts, reindexSpaceCharts:
		return "chart"
	default:
		return ""
	}
}

var (
	searchReindexProjectSources = []reindexCatalogSource{
		reindexProjectViews,
		reindexProjectDashboards,
		reindexProjectCharts,
	}
	searchReindexSpaceSources = []reindexCatalogSource{
		reindexSpaceViews,
		reindexSpaceDashboards,
		reindexSpaceCharts,
	}
)

// ReindexSearch rebuilds search_documents for a single project (when projectID
// is non-empty) or for all projects and space-scoped catalog objects.
func (s *Service) ReindexSearch(ctx context.Context, projectID string) (ReindexResult, error) {
	var result ReindexResult
	if s == nil || s.tx == nil || s.tx.DB() == nil {
		return result, platformdb.ErrNilDB
	}
	if projectID != "" && !searchbiz.ConfigIdentifier.MatchString(projectID) {
		return result, errs.Invalid("invalid_search_project", "项目标识无效")
	}
	var after searchReindexProject
	for {
		rows, err := s.tx.DB().QueryContext(ctx, `SELECT tenant_id,id FROM projects
			WHERE ($1='' OR id=$1) AND (tenant_id,id)>($2,$3)
			ORDER BY tenant_id,id LIMIT $4`, projectID, after.tenantID, after.id, searchReindexBatchSize)
		if err != nil {
			return result, err
		}
		projects, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (searchReindexProject, error) {
			var project searchReindexProject
			err := row.Scan(&project.tenantID, &project.id)
			return project, err
		})
		if err != nil {
			return result, err
		}
		for _, project := range projects {
			if err := s.reindexSearchProject(ctx, project, &result); err != nil {
				return result, err
			}
			after = project
		}
		if len(projects) < searchReindexBatchSize {
			break
		}
	}
	if projectID != "" {
		if result.Projects == 0 {
			return result, errs.NotFound("search_project_not_found", "项目不存在")
		}
		return result, nil
	}
	for _, source := range searchReindexSpaceSources {
		if err := s.reindexSearchCatalog(ctx, searchReindexProject{}, source, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s *Service) reindexSearchProject(ctx context.Context, project searchReindexProject, result *ReindexResult) error {
	var indexed bool
	for after := ""; ; {
		next, count, err := s.reindexSearchRecordBatch(ctx, project, after, !indexed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !indexed {
			result.Projects++
			indexed = true
		}
		result.Records += count
		if count < searchReindexBatchSize {
			break
		}
		after = next
	}
	for _, source := range searchReindexProjectSources {
		if err := s.reindexSearchCatalog(ctx, project, source, result); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) reindexSearchRecordBatch(ctx context.Context, project searchReindexProject, after string, indexProject bool) (string, int, error) {
	var next string
	var count int
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		var title string
		if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN deleted_at IS NULL THEN name ELSE '' END
			FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, project.tenantID, project.id).Scan(&title); err != nil {
			return err
		}
		if indexProject {
			if err := writeCatalogSearchTitle(ctx, tx, project.tenantID, project.id, "project", project.id, title); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id)=($1,$2)
			AND ($3='' OR id>NULLIF($3,'')::uuid) ORDER BY id LIMIT $4`,
			project.tenantID, project.id, after, searchReindexBatchSize)
		if err != nil {
			return err
		}
		ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return err
		}
		if err := syncRecordSearchDocumentsBatch(ctx, tx, project.tenantID, project.id, ids); err != nil {
			return err
		}
		count = len(ids)
		if count == 0 {
			next = after
		} else {
			next = ids[count-1]
		}
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return next, count, nil
}

func (s *Service) reindexSearchCatalog(ctx context.Context, project searchReindexProject, source reindexCatalogSource, result *ReindexResult) error {
	after := searchDocumentKey{tenantID: project.tenantID}
	for {
		documents, err := s.reindexSearchCatalogBatch(ctx, project, source, after)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		result.Catalog += len(documents)
		if len(documents) < searchReindexBatchSize {
			return nil
		}
		after = documents[len(documents)-1].key
	}
}

func (s *Service) reindexSearchCatalogBatch(ctx context.Context, project searchReindexProject, source reindexCatalogSource,
	after searchDocumentKey,
) ([]searchDocumentWrite, error) {
	var documents []searchDocumentWrite
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if project.id != "" {
			var id string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
				project.tenantID, project.id).Scan(&id); err != nil {
				return err
			}
		}
		rows, err := queryReindexCatalogRows(ctx, tx, source, after.tenantID, project.id, after.objectID)
		if err != nil {
			return err
		}
		kind := source.objectKind()
		documents, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (searchDocumentWrite, error) {
			write := searchDocumentWrite{key: searchDocumentKey{objectKind: kind, fragmentKind: "title"}}
			err := row.Scan(&write.key.tenantID, &write.key.projectID, &write.key.objectID, &write.raw)
			return write, err
		})
		if err != nil {
			return err
		}
		return upsertSearchDocuments(ctx, tx, documents)
	})
	if err != nil {
		return nil, err
	}
	return documents, nil
}

func queryReindexCatalogRows(ctx context.Context, tx *sql.Tx, source reindexCatalogSource,
	afterTenantID, projectID, afterObjectID string,
) (*sql.Rows, error) {
	switch source {
	case reindexProjectViews:
		return tx.QueryContext(ctx, `SELECT v.tenant_id,v.project_id,v.id,COALESCE(v.settings->>'name','')
			FROM project_views v WHERE (v.tenant_id,v.project_id)=($1,$2) AND v.id>$3 AND v.deleted_at IS NULL
			ORDER BY v.id LIMIT $4 FOR UPDATE OF v`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	case reindexProjectDashboards:
		return tx.QueryContext(ctx, `SELECT board.tenant_id,board.project_id,board.id::text,board.name
			FROM metric_boards board WHERE (board.tenant_id,board.project_id)=($1,$2)
				AND ($3='' OR board.id>NULLIF($3,'')::uuid) AND board.deleted_at IS NULL
			ORDER BY board.id LIMIT $4 FOR UPDATE OF board`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	case reindexProjectCharts:
		return tx.QueryContext(ctx, `SELECT chart.tenant_id,COALESCE(chart.project_id,''),chart.id::text,chart.name
			FROM metric_charts chart LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
			WHERE chart.tenant_id=$1 AND COALESCE(chart.project_id,board.project_id)=$2
				AND ($3='' OR chart.id>NULLIF($3,'')::uuid) AND chart.deleted_at IS NULL
			ORDER BY chart.id LIMIT $4 FOR UPDATE OF chart`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	case reindexSpaceViews:
		return tx.QueryContext(ctx, `SELECT v.tenant_id,''::text,v.id,COALESCE(v.settings->>'name','')
			FROM panorama_views v WHERE (v.tenant_id,v.id)>($1,$3) AND v.deleted_at IS NULL AND $2::text=''
			ORDER BY v.tenant_id,v.id LIMIT $4 FOR UPDATE OF v`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	case reindexSpaceDashboards:
		return tx.QueryContext(ctx, `SELECT board.tenant_id,''::text,board.id::text,board.name
			FROM metric_boards board WHERE board.project_id IS NULL
				AND (board.tenant_id>$1 OR (board.tenant_id=$1 AND board.id>NULLIF($3,'')::uuid))
				AND board.deleted_at IS NULL AND $2::text=''
			ORDER BY board.tenant_id,board.id LIMIT $4 FOR UPDATE OF board`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	case reindexSpaceCharts:
		return tx.QueryContext(ctx, `SELECT chart.tenant_id,''::text,chart.id::text,chart.name
			FROM metric_charts chart LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
			WHERE chart.project_id IS NULL AND board.project_id IS NULL
				AND (chart.tenant_id>$1 OR (chart.tenant_id=$1 AND chart.id>NULLIF($3,'')::uuid))
				AND chart.deleted_at IS NULL AND $2::text=''
			ORDER BY chart.tenant_id,chart.id LIMIT $4 FOR UPDATE OF chart`,
			afterTenantID, projectID, afterObjectID, searchReindexBatchSize)
	default:
		return nil, errors.New("unknown search catalog reindex source")
	}
}
