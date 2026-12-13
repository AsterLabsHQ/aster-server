package search

import (
	"context"
	"database/sql"
)

func writeCatalogSearchTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, id, title string) error {
	return upsertSearchDocument(ctx, tx, searchDocumentKey{
		tenantID: tenantID, projectID: projectID, objectKind: kind, objectID: id, fragmentKind: "title",
	}, title, false)
}

func seedDemoCatalogSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE (tenant_id,id)=($1,$2)`, tenantID, projectID).Scan(&name); err != nil {
		return err
	}
	return writeCatalogSearchTitle(ctx, tx, tenantID, projectID, "project", projectID, name)
}
