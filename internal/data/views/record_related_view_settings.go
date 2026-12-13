package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func validateRecordRelatedViewSettingsScope(projectID, recordID, viewID string) error {
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) || !configIdentifier.MatchString(viewID) {
		return invalid("invalid_related_view_settings", "请选择有效的项目、工作项和关联视图")
	}
	return nil
}

func staleRecordRelatedViewSettings() error {
	return conflict("stale_related_view_settings", "详情表单或关联视图设置已更改，请重新加载")
}

func (s *Service) GetRecordRelatedViewSettings(ctx context.Context, actor Actor, projectID, recordID, viewID string) (RecordRelatedViewSettings, error) {
	if actor.IsApplication() {
		return RecordRelatedViewSettings{}, applicationOperationForbidden()
	}
	if err := validateRecordRelatedViewSettingsScope(projectID, recordID, viewID); err != nil {
		return RecordRelatedViewSettings{}, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) (RecordRelatedViewSettings, error) {
		resolved, err := s.collaborators.RelatedViewSettings.AuthorizeRead(ctx, tx, actor, projectID, recordID, viewID)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		settings, err := readRecordRelatedViewSettings(ctx, tx, actor.TenantID(), projectID, recordID, resolved)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		settings.CanEdit = resolved.CanEdit
		if !settings.CanEdit {
			settings.Operations = nil
		} else if settings.HasOverride {
			settings.Operations.Bindings = nil
			if err := resolved.ValidateOperations(ctx, *settings.Operations); err != nil {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "invalid_related_view_column" {
					return RecordRelatedViewSettings{}, err
				}
				settings.Operations = nil
			}
		}
		return settings, nil
	})
}

func (s *Service) PutRecordRelatedViewSettings(ctx context.Context, actor Actor, projectID, recordID, viewID string,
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
		normalized, err := s.collaborators.RelatedViewSettings.NormalizeOperations(*input.Operations)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		operations = &normalized
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (RecordRelatedViewSettings, error) {
		resolved, err := s.collaborators.RelatedViewSettings.AuthorizeWrite(ctx, tx, actor, projectID, recordID, viewID,
			input.ExpectedConfigRevision, input.ExpectedFormID)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		settings, err := readRecordRelatedViewSettings(ctx, tx, actor.TenantID(), projectID, recordID, resolved)
		if err != nil {
			return RecordRelatedViewSettings{}, err
		}
		if settings.Revision != input.ExpectedRevision {
			return RecordRelatedViewSettings{}, staleRecordRelatedViewSettings()
		}
		var encoded any
		if operations != nil {
			if err := resolved.ValidateOperations(ctx, *operations); err != nil {
				return RecordRelatedViewSettings{}, err
			}
			var previous viewsmodel.RelatedViewBindings
			if settings.Operations != nil {
				previous = settings.Operations.Bindings
			}
			data, err := json.Marshal(viewsmodel.StoredRelatedViewOperations{
				RecordRelatedViewOperations: *operations,
				Choices:                     resolved.CurrentChoices.Capture(operations.Filter, previous),
			})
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
		RETURNING revision`, actor.TenantID(), projectID, recordID, resolved.ConfigRevision, resolved.FormID, viewID, encoded, actor.MemberID()).Scan(&settings.Revision); err != nil {
			return RecordRelatedViewSettings{}, err
		}
		settings.CanEdit, settings.HasOverride, settings.Operations = true, operations != nil, operations
		if err := s.appendProjectEvent(ctx, tx, actor, projectID, "work_item.related_view_settings_updated",
			"record_related_view_settings", recordID, settings.Revision, map[string]any{
				"viewId": viewID, "formId": resolved.FormID, "configRevision": resolved.ConfigRevision, "hasOverride": settings.HasOverride,
			}); err != nil {
			return RecordRelatedViewSettings{}, err
		}
		return settings, nil
	})
}

func readRecordRelatedViewSettings(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, resolved RelatedViewSettingsContext) (RecordRelatedViewSettings, error) {
	settings := RecordRelatedViewSettings{
		ViewID:         resolved.ViewID,
		FormID:         resolved.FormID,
		ConfigRevision: resolved.ConfigRevision,
	}
	if !resolved.HasCollaboratorsPolicy {
		return settings, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT revision,operations FROM record_related_view_settings
		WHERE (tenant_id,project_id,record_id,config_revision,form_id,view_id) = ($1,$2,$3,$4,$5,$6)`,
		tenantID, projectID, recordID, resolved.ConfigRevision, resolved.FormID, resolved.ViewID).
		Scan(&settings.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err == nil && raw != nil {
		settings.HasOverride = true
		var stored viewsmodel.StoredRelatedViewOperations
		err = json.Unmarshal(raw, &stored)
		settings.Operations = &stored.RecordRelatedViewOperations
		settings.Operations.Bindings = stored.Choices
	}
	return settings, err
}
