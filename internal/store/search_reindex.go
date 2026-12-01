package store

import (
	"context"
	"database/sql"
	"errors"
)

const searchReindexBatchSize = 250

type SearchReindexResult struct {
	Projects int
	Records  int
	Catalog  int
}

type searchReindexProject struct {
	tenantID string
	id       string
}

func (s *Store) ReindexSearch(ctx context.Context, projectID string) (SearchReindexResult, error) {
	var result SearchReindexResult
	if projectID != "" && !configIdentifier.MatchString(projectID) {
		return result, invalid("invalid_search_project", "项目标识无效")
	}
	var after searchReindexProject
	for {
		projects, err := queryRows(ctx, s.db, func(row scanner) (searchReindexProject, error) {
			var project searchReindexProject
			err := row.Scan(&project.tenantID, &project.id)
			return project, err
		}, `SELECT tenant_id,id FROM projects
			WHERE ($1='' OR id=$1) AND (tenant_id,id)>($2,$3)
			ORDER BY tenant_id,id LIMIT $4`, projectID, after.tenantID, after.id, searchReindexBatchSize)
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
			return result, missing("search_project_not_found", "项目不存在")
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

func (s *Store) reindexSearchProject(ctx context.Context, project searchReindexProject, result *SearchReindexResult) error {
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

func (s *Store) reindexSearchRecordBatch(ctx context.Context, project searchReindexProject, after string, indexProject bool) (string, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback()
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN deleted_at IS NULL THEN name ELSE '' END
		FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, project.tenantID, project.id).Scan(&title); err != nil {
		return "", 0, err
	}
	if indexProject {
		if err := writeCatalogSearchTitle(ctx, tx, project.tenantID, project.id, "project", project.id, title); err != nil {
			return "", 0, err
		}
	}
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM records WHERE (tenant_id,project_id)=($1,$2)
		AND ($3='' OR id>NULLIF($3,'')::uuid) ORDER BY id LIMIT $4`,
		project.tenantID, project.id, after, searchReindexBatchSize)
	if err != nil {
		return "", 0, err
	}
	if err := syncRecordSearchDocumentsBatch(ctx, tx, project.tenantID, project.id, ids); err != nil {
		return "", 0, err
	}
	if err := tx.Commit(); err != nil {
		return "", 0, err
	}
	if len(ids) == 0 {
		return after, 0, nil
	}
	return ids[len(ids)-1], len(ids), nil
}

type searchReindexCatalogSource struct {
	kind  string
	query string
}

var searchReindexProjectSources = []searchReindexCatalogSource{
	{"view", `SELECT v.tenant_id,v.project_id,v.id,COALESCE(v.settings->>'name','')
		FROM project_views v WHERE (v.tenant_id,v.project_id)=($1,$2) AND v.id>$3 AND v.deleted_at IS NULL
		ORDER BY v.id LIMIT $4 FOR UPDATE OF v`},
	{"dashboard", `SELECT board.tenant_id,board.project_id,board.id::text,board.name
		FROM metric_boards board WHERE (board.tenant_id,board.project_id)=($1,$2)
			AND ($3='' OR board.id>NULLIF($3,'')::uuid) AND board.deleted_at IS NULL
		ORDER BY board.id LIMIT $4 FOR UPDATE OF board`},
	{"chart", `SELECT chart.tenant_id,COALESCE(chart.project_id,''),chart.id::text,chart.name
		FROM metric_charts chart LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
		WHERE chart.tenant_id=$1 AND COALESCE(chart.project_id,board.project_id)=$2
			AND ($3='' OR chart.id>NULLIF($3,'')::uuid) AND chart.deleted_at IS NULL
		ORDER BY chart.id LIMIT $4 FOR UPDATE OF chart`},
}

var searchReindexSpaceSources = []searchReindexCatalogSource{
	{"view", `SELECT v.tenant_id,''::text,v.id,COALESCE(v.settings->>'name','')
		FROM panorama_views v WHERE (v.tenant_id,v.id)>($1,$3) AND v.deleted_at IS NULL AND $2::text=''
		ORDER BY v.tenant_id,v.id LIMIT $4 FOR UPDATE OF v`},
	{"dashboard", `SELECT board.tenant_id,''::text,board.id::text,board.name
		FROM metric_boards board WHERE board.project_id IS NULL
			AND (board.tenant_id>$1 OR (board.tenant_id=$1 AND board.id>NULLIF($3,'')::uuid))
			AND board.deleted_at IS NULL AND $2::text=''
		ORDER BY board.tenant_id,board.id LIMIT $4 FOR UPDATE OF board`},
	{"chart", `SELECT chart.tenant_id,''::text,chart.id::text,chart.name
		FROM metric_charts chart LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
		WHERE chart.project_id IS NULL AND board.project_id IS NULL
			AND (chart.tenant_id>$1 OR (chart.tenant_id=$1 AND chart.id>NULLIF($3,'')::uuid))
			AND chart.deleted_at IS NULL AND $2::text=''
		ORDER BY chart.tenant_id,chart.id LIMIT $4 FOR UPDATE OF chart`},
}

func (s *Store) reindexSearchCatalog(ctx context.Context, project searchReindexProject, source searchReindexCatalogSource, result *SearchReindexResult) error {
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

func (s *Store) reindexSearchCatalogBatch(ctx context.Context, project searchReindexProject, source searchReindexCatalogSource,
	after searchDocumentKey,
) ([]searchDocumentWrite, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if project.id != "" {
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
			project.tenantID, project.id).Scan(&id); err != nil {
			return nil, err
		}
	}
	documents, err := queryRows(ctx, tx, func(row scanner) (searchDocumentWrite, error) {
		write := searchDocumentWrite{key: searchDocumentKey{objectKind: source.kind, fragmentKind: "title"}}
		err := row.Scan(&write.key.tenantID, &write.key.projectID, &write.key.objectID, &write.raw)
		return write, err
	}, source.query, after.tenantID, project.id, after.objectID, searchReindexBatchSize)
	if err != nil {
		return nil, err
	}
	if err := upsertSearchDocuments(ctx, tx, documents); err != nil {
		return nil, err
	}
	return documents, tx.Commit()
}
