package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type RecordRelatedViewSettings struct {
	ViewID         string                       `json:"viewId"`
	FormID         string                       `json:"formId"`
	ConfigRevision int64                        `json:"configRevision"`
	Revision       int64                        `json:"revision"`
	CanEdit        bool                         `json:"canEdit"`
	HasOverride    bool                         `json:"hasOverride"`
	Operations     *RecordRelatedViewOperations `json:"operations,omitempty"`
}

type RecordRelatedViewSettingsInput struct {
	ExpectedConfigRevision int64                        `json:"expectedConfigRevision"`
	ExpectedFormID         string                       `json:"expectedFormId"`
	ExpectedRevision       int64                        `json:"expectedRevision"`
	Operations             *RecordRelatedViewOperations `json:"operations,omitempty"`
	ResetToDefaults        bool                         `json:"resetToDefaults,omitempty"`
}

func (settings RecordRelatedViewSettings) effectiveOperations(view ProjectDetailRelatedView) *RecordRelatedViewOperations {
	if settings.HasOverride {
		return settings.Operations
	}
	return view.DefaultOperations
}

func (s *Store) GetRecordRelatedViewSettings(ctx context.Context, actor Principal, projectID, recordID, viewID string) (RecordRelatedViewSettings, error) {
	if actor.IsApplication() {
		return RecordRelatedViewSettings{}, applicationOperationForbidden()
	}
	if err := validateRecordRelatedViewSettingsScope(projectID, recordID, viewID); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	defer tx.Rollback()
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, anchor.ID, anchor.configRevision, viewID)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	settings.CanEdit, err = recordRelatedViewSettingsEditAllowed(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if !settings.CanEdit {
		settings.Operations = nil
	} else if settings.HasOverride {
		if err := validateRecordRelatedViewSettingsOperations(ctx, anchor, view, *settings.Operations); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_related_view_column" {
				return RecordRelatedViewSettings{}, err
			}
			settings.Operations = nil
		}
	}
	return settings, tx.Commit()
}

func (s *Store) PutRecordRelatedViewSettings(ctx context.Context, actor Principal, projectID, recordID, viewID string,
	input RecordRelatedViewSettingsInput,
) (RecordRelatedViewSettings, error) {
	if actor.IsApplication() {
		return RecordRelatedViewSettings{}, applicationOperationForbidden()
	}
	if err := validateRecordRelatedViewSettingsScope(projectID, recordID, viewID); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if input.ExpectedConfigRevision < 1 || input.ExpectedRevision < 0 || !configIdentifier.MatchString(input.ExpectedFormID) ||
		(input.Operations != nil) == input.ResetToDefaults {
		return RecordRelatedViewSettings{}, invalid("invalid_related_view_settings", "请提供当前关联视图版本，并选择保存操作或恢复默认")
	}
	var operations *RecordRelatedViewOperations
	if input.Operations != nil {
		normalized, err := normalizeRecordRelatedViewOperations(RecordRelatedViewQuery{
			Filter: input.Operations.Filter, SortColumnID: input.Operations.SortColumnID,
			SortDirection: input.Operations.SortDirection, GroupColumnID: input.Operations.GroupColumnID,
		})
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		operations = &normalized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	defer tx.Rollback()
	_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	// This action can be granted to a viewer. The writing flag locks any
	// permission groups needed for the underlying work-item read.
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin", writing: true}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if input.ExpectedConfigRevision != revision {
		return RecordRelatedViewSettings{}, conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
	}
	record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}
	view, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, viewID)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if view.formID != input.ExpectedFormID {
		return RecordRelatedViewSettings{}, staleRecordRelatedViewSettings()
	}
	allowed, err := recordRelatedViewSettingsEditAllowed(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if !allowed {
		return RecordRelatedViewSettings{}, &Error{Code: "related_view_settings_forbidden", Message: "当前成员无权修改此关联视图的设置", Status: 403}
	}
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewSettings{}, err
	}
	if settings.Revision != input.ExpectedRevision {
		return RecordRelatedViewSettings{}, staleRecordRelatedViewSettings()
	}
	var encoded any
	if operations != nil {
		if err := validateRecordRelatedViewSettingsOperations(ctx, anchor, view, *operations); err != nil {
			return RecordRelatedViewSettings{}, err
		}
		data, err := json.Marshal(operations)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		encoded = string(data)
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO record_related_view_settings (
		tenant_id,project_id,record_id,config_revision,form_id,view_id,revision,operations,created_by_member_id,updated_by_member_id
	) VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8,$8)
	ON CONFLICT (tenant_id,project_id,record_id,config_revision,form_id,view_id) DO UPDATE SET
		revision = record_related_view_settings.revision + 1,
		operations = EXCLUDED.operations,
		updated_at = GREATEST(record_related_view_settings.updated_at, clock_timestamp()),
		updated_by_member_id = EXCLUDED.updated_by_member_id
	RETURNING revision`, actor.TenantID, projectID, recordID, revision, view.formID, viewID, encoded, actor.MemberID).Scan(&settings.Revision); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	settings.CanEdit, settings.HasOverride, settings.Operations = true, operations != nil, operations
	if err := appendEvent(ctx, tx, actor, projectID, "work_item.related_view_settings_updated",
		eventResource{Type: "record_related_view_settings", ID: recordID, Revision: settings.Revision}, map[string]any{
			"viewId": viewID, "formId": view.formID, "configRevision": revision, "hasOverride": settings.HasOverride,
		}); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	return settings, tx.Commit()
}

func validateRecordRelatedViewSettingsScope(projectID, recordID, viewID string) error {
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) || !configIdentifier.MatchString(viewID) {
		return invalid("invalid_related_view_settings", "请选择有效的项目、工作项和关联视图")
	}
	return nil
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
	if !operations.active() {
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
	columns, err := operations.columns(available)
	if err != nil || operations.Filter == nil {
		return err
	}
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	_, err = relatedViewMappedFilter(*operations.Filter, byID, func(any) string { return "$1" })
	return err
}
