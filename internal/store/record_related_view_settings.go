package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/viewskit"
)

type (
	RecordRelatedViewSettings      = viewskit.RecordRelatedViewSettings
	RecordRelatedViewSettingsInput = viewskit.RecordRelatedViewSettingsInput
)

func effectiveRecordRelatedViewOperations(settings RecordRelatedViewSettings, view ProjectDetailRelatedView) *RecordRelatedViewOperations {
	if settings.HasOverride {
		return settings.Operations
	}
	return view.DefaultOperations
}

func staleRecordRelatedViewSettings() error {
	return conflict("stale_related_view_settings", "详情表单或关联视图设置已更改，请重新加载")
}

func readRecordRelatedViewSettings(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) (RecordRelatedViewSettings, error) {
	settings := RecordRelatedViewSettings{ViewID: view.definition.ID, FormID: view.formID, ConfigRevision: anchor.configRevision}
	if view.definition.Collaborators == nil {
		return settings, nil
	}
	var raw []byte
	err := anchor.access.tx.QueryRowContext(ctx, `SELECT revision,operations FROM record_related_view_settings
		WHERE (tenant_id,project_id,record_id,config_revision,form_id,view_id) = ($1,$2,$3,$4,$5,$6)`,
		anchor.access.actor.TenantID, anchor.ProjectID, anchor.ID, anchor.configRevision, view.formID, view.definition.ID).
		Scan(&settings.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err == nil && raw != nil {
		settings.HasOverride = true
		settings.Operations = &RecordRelatedViewOperations{}
		err = json.Unmarshal(raw, settings.Operations)
	}
	return settings, err
}

func recordRelatedViewSettingsEditAllowed(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) (bool, error) {
	rule := view.definition.Collaborators
	if rule == nil {
		return false, nil
	}
	access := anchor.access
	if access.admin || rule.AnyMember {
		return true, nil
	}
	if !rule.Creator && len(rule.RoleIDs) == 0 {
		return false, nil
	}
	var allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id,r.id) = ($1,$2,$3)
		AND (($5 AND r.created_by_member_id = $4) OR EXISTS (
			SELECT 1 FROM record_role_assignments a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id) = (r.tenant_id,r.project_id,r.id,$4)
			AND a.role_id = ANY($6::text[]) AND NOT COALESCE(r.inactive_role_ids ? a.role_id, false)
		)))`, access.actor.TenantID, anchor.ProjectID, anchor.ID, access.memberID(), rule.Creator, rule.RoleIDs).Scan(&allowed)
	return allowed, err
}

func validateRecordRelatedViewSettingsOperations(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView,
	operations RecordRelatedViewOperations,
) error {
	if !operations.Active() {
		return nil
	}
	sources, _, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return err
	}
	query := newRelatedViewSQL(anchor)
	candidates, err := query.candidates(sources, nil)
	if err != nil {
		return err
	}
	available, err := discoverRelatedViewOperationColumns(ctx, query, candidates, view.definition.Columns, len(sources) > 0)
	if err != nil {
		return err
	}
	columns, err := recordRelatedViewOperationsColumns(operations, available)
	if err != nil || operations.Filter == nil {
		return err
	}
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	_, err = relatedViewMappedFilter(*operations.Filter, byID, func(any) string { return "$1" })
	return err
}
