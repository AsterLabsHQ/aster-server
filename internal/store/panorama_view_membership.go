package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/viewskit"
)

type (
	PanoramaViewRecordRef       = viewskit.PanoramaViewRecordRef
	PanoramaViewMembershipInput = viewskit.PanoramaViewMembershipInput
)

func normalizePanoramaViewScope(input *PanoramaViewInput) error {
	switch input.Scope {
	case "", viewScopeCondition:
		input.Scope = ""
	case viewScopeFixed:
	default:
		return invalid("invalid_panorama_view_scope", "请选择条件范围或固定范围全景视图")
	}
	return nil
}

func invalidPanoramaViewMembership() error {
	return invalid("invalid_panorama_view_membership", "请选择可访问且属于视图来源的工作项，单次最多 500 项且增删不能重复")
}

func checkPanoramaViewRecords(ctx context.Context, tx *sql.Tx, actor Principal, sources []PanoramaViewSource, roles map[string]string,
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
			_, _, currentRole, err := projectRoleAccess(ctx, tx, actor, projectID, false)
			if panoramaSourceUnavailable(err) {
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

func checkPanoramaProjectRecords(ctx context.Context, tx *sql.Tx, actor Principal, projectID, role string, typeIDs, ids []string, activeOnly bool) error {
	type item struct{ id, typeID string }
	rows, err := queryRows(ctx, tx, func(row scanner) (item, error) {
		var record item
		err := row.Scan(&record.id, &record.typeID)
		return record, err
	}, `SELECT id,type_id FROM records WHERE (tenant_id,project_id)=($1,$2)
		AND type_id=ANY($3::text[]) AND id=ANY($4::uuid[])`, actor.TenantID, projectID, typeIDs, ids)
	if err != nil {
		return err
	}
	if len(rows) != len(ids) {
		return invalidPanoramaViewMembership()
	}
	byType := make(map[string][]string)
	for _, record := range rows {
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
