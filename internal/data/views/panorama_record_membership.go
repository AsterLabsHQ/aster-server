package views

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func CheckPanoramaViewRecordsTx(ctx context.Context, tx *sql.Tx, actor Actor, sources []PanoramaViewSource, roles map[string]string,
	refs []PanoramaViewRecordRef, activeOnly bool,
) error {
	if len(refs) == 0 {
		return nil
	}
	typesByProject := make(map[string][]string)
	for _, source := range sources {
		typesByProject[source.ProjectID] = append(typesByProject[source.ProjectID], source.TypeID)
	}
	idsByProject := make(map[string][]string)
	for _, ref := range refs {
		idsByProject[ref.ProjectID] = append(idsByProject[ref.ProjectID], ref.RecordID)
	}
	for _, projectID := range slices.Sorted(maps.Keys(idsByProject)) {
		allowedTypes, ids := typesByProject[projectID], idsByProject[projectID]
		if len(allowedTypes) == 0 {
			return invalidPanoramaViewMembership()
		}
		role := roles[projectID]
		if role == "" {
			_, currentRole, err := authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, false)
			if issue, ok := errs.As(err); ok && (issue.Status == 403 || issue.Status == 404) {
				return invalidPanoramaViewMembership()
			}
			if err != nil {
				return err
			}
			role = currentRole
		}
		if err := checkPanoramaProjectRecords(ctx, tx, actor, projectID, role, allowedTypes, ids, activeOnly); err != nil {
			return err
		}
	}
	return nil
}

func checkPanoramaProjectRecords(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, typeIDs, ids []string, activeOnly bool) error {
	type item struct{ id, typeID string }
	rows, err := tx.QueryContext(ctx, `SELECT id,type_id FROM records WHERE (tenant_id,project_id)=($1,$2)
		AND type_id=ANY($3::text[]) AND id=ANY($4::uuid[])`, actor.TenantID(), projectID, typeIDs, ids)
	if err != nil {
		return err
	}
	records, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (item, error) {
		var record item
		err := row.Scan(&record.id, &record.typeID)
		return record, err
	})
	if err != nil {
		return err
	}
	if len(records) != len(ids) {
		return invalidPanoramaViewMembership()
	}
	byType := make(map[string][]string)
	for _, record := range records {
		byType[record.typeID] = append(byType[record.typeID], record.id)
	}
	for _, typeID := range slices.Sorted(maps.Keys(byType)) {
		if err := checkFixedViewRecords(ctx, tx, actor, projectID, typeID, role, byType[typeID], activeOnly); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "invalid_fixed_view_membership" {
				return invalidPanoramaViewMembership()
			}
			return err
		}
	}
	return nil
}
