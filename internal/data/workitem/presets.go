package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	recordPresetCreatedEvent = "project.record_preset_created"
	recordPresetUpdatedEvent = "project.record_preset_updated"
	recordPresetDeletedEvent = "project.record_preset_deleted"
	recordPresetReturning    = `id::text, type_id, name, description, title, revision, created_by_member_id, created_at, updated_at, attributes`
)

func (access recordAccess) projectPresetValues(ctx context.Context, item workitembiz.RecordPreset) (workitembiz.RecordPreset, error) {
	probe := workitembiz.Record{TypeID: item.TypeID, Values: item.Values}
	projected, err := access.projectRecordFieldValues(ctx, probe, item.Values)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if projected == nil {
		projected = map[string]json.RawMessage{}
	}
	item.Values = projected
	return item, nil
}

func requireUniquePresetName(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID, name, excludeID string) error {
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_presets
		WHERE (tenant_id, project_id, type_id) = ($1, $2, $3)
		  AND lower(name) = lower($4)
		  AND ($5::uuid IS NULL OR id <> $5::uuid)
	)`, tenantID, projectID, typeID, name, sql.NullString{String: excludeID, Valid: excludeID != ""}).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return conflict("record_preset_name_exists", "同一工作项类型下已存在同名预设")
	}
	return nil
}

func (s *Service) appendRecordPresetEvent(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string, preset workitembiz.RecordPreset) error {
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType,
		ProjectEventResource{Type: "record_preset", ID: preset.ID, Revision: preset.Revision},
		map[string]any{"presetId": preset.ID, "typeId": preset.TypeID, "name": preset.Name})
}

func validatePresetValues(ctx context.Context, access recordAccess, definition configmodel.ProjectDefinition,
	kind configmodel.ProjectWorkItemType, values map[string]json.RawMessage,
) (map[string]json.RawMessage, error) {
	if len(values) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	probe := workitembiz.Record{TypeID: kind.ID}
	if err := access.checkFieldWrites(ctx, probe, values); err != nil {
		return nil, err
	}
	fields := projectTypeFields(definition, kind)
	cleaned, err := workitemmodel.NormalizePresetValues(fields, values)
	if err != nil {
		return nil, access.describeFieldError(ctx, probe, nil, err)
	}
	members := make(map[string]struct{})
	for id, raw := range cleaned {
		collectNewFieldMembers(members, fields[id], nil, raw)
	}
	if err := validateNewFieldMembers(ctx, access.tx, access.actor.TenantID(), access.projectID, members); err != nil {
		return nil, err
	}
	return cleaned, nil
}

func loadRecordPresetWriteAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "record_preset.write")
	if err != nil {
		return recordAccess{}, err
	}
	return loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
}

func (s *Service) CreateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.CreateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPreset{}, applicationOperationForbidden()
	}
	input, err := input.Normalize()
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	var created workitembiz.RecordPreset
	// The exclusive project lock serializes checks of the name and count.
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordPresetWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)

		typeID, title := input.TypeID, input.Title
		var values map[string]json.RawMessage
		if input.TypeID != "" {
			if err := access.loadCreatableRecordType(ctx, input.TypeID, true); err != nil {
				return err
			}
			definition, err := access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
			if err != nil {
				return err
			}
			kind, err := configuredProjectType(definition, input.TypeID)
			if err != nil {
				return err
			}
			values, err = validatePresetValues(ctx, access, definition, kind, input.Values)
			if err != nil {
				return err
			}
		} else {
			if err := access.lockRecordForCopy(ctx, input.SourceRecordID); err != nil {
				return err
			}
			if err := access.requireRecordVisibility(ctx, input.SourceRecordID, false); err != nil {
				return err
			}
			source, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, input.SourceRecordID)
			if err != nil {
				return err
			}
			if err := access.loadCreatableRecordType(ctx, source.TypeID, true); err != nil {
				return err
			}
			cfg, err := access.presetCopyContext(ctx, source, revision)
			if err != nil {
				return err
			}
			copyInput := workitemmodel.PlanRecordCopy(source, cfg).Input
			typeID, title, values = source.TypeID, copyInput.Title, copyInput.Values
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id) = ($1, $2)`,
			actor.TenantID(), projectID).Scan(&count); err != nil {
			return err
		}
		if err := workitemmodel.RequireRecordPresetCapacity(count); err != nil {
			return err
		}
		if err := requireUniquePresetName(ctx, tx, actor.TenantID(), projectID, typeID, input.Name, ""); err != nil {
			return err
		}

		rawValues, err := workitemmodel.EncodePresetValues(values)
		if err != nil {
			return err
		}
		id, err := newSystemID()
		if err != nil {
			return err
		}
		created, err = workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `INSERT INTO record_presets (
			tenant_id, project_id, id, type_id, name, description, title, attributes,
			revision, created_by_member_id, created_at, updated_at
		) VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8::jsonb, 1, $9, statement_timestamp(), statement_timestamp())
		RETURNING `+recordPresetReturning,
			actor.TenantID(), projectID, id, typeID, input.Name, input.Description, title, string(rawValues), actor.MemberID()))
		if err != nil {
			return err
		}
		return s.appendRecordPresetEvent(ctx, tx, actor, projectID, recordPresetCreatedEvent, created)
	})
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return created, nil
}

func (access recordAccess) loadRecordPresetForWrite(ctx context.Context, presetID string, notFoundErr error) (workitembiz.RecordPreset, configmodel.WorkItemActionPolicy, error) {
	if !workitembiz.ValidWorkItemID(presetID) {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, notFoundErr
	}
	var rawPolicy, rawGroups []byte
	item, err := workitemtx.ScanRecordPreset(access.tx.QueryRowContext(ctx, `SELECT `+workitemtx.PresetColumns+`, kind.action_policy, to_jsonb(kind.read_group_ids)
		FROM record_presets p
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
		WHERE (p.tenant_id, p.project_id, p.id) = ($1, $2, $3::uuid)`,
		access.actor.TenantID(), access.projectID, presetID), &rawPolicy, &rawGroups)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, notFoundErr
	}
	if err != nil {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
	}
	allowed, err := access.canReadTypeGroups(ctx, groups, true)
	if err != nil {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
	}
	if !allowed {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, notFoundErr
	}
	var policy configmodel.WorkItemActionPolicy
	if len(rawPolicy) > 0 {
		if err := json.Unmarshal(rawPolicy, &policy); err != nil {
			return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
		}
	}
	return item, policy, nil
}

func (access recordAccess) loadMutableRecordPreset(ctx context.Context, presetID string, revision int64) (workitembiz.RecordPreset, error) {
	current, policy, err := access.loadRecordPresetForWrite(ctx, presetID, missing("record_preset_not_found", "工作项预设不存在或无法访问"))
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if !access.admin {
		canCreate, err := access.allowsCreateAction(ctx, policy.Create, true)
		if err != nil {
			return workitembiz.RecordPreset{}, err
		}
		if !canCreate {
			return workitembiz.RecordPreset{}, recordActionForbidden()
		}
	}
	if err := current.RequireMutation(access.actor.MemberID(), access.admin, revision); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return current, nil
}

func (s *Service) UpdateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, input workitembiz.UpdateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPreset{}, applicationOperationForbidden()
	}
	input, err := input.Normalize()
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	var updated workitembiz.RecordPreset
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordPresetWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)

		current, err := access.loadMutableRecordPreset(ctx, presetID, input.Revision)
		if err != nil {
			return err
		}

		patch := input
		var fieldAccess map[string]workitemmodel.CopyFieldAccess
		if input.Values != nil {
			definition, err := access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
			if err != nil {
				return err
			}
			kind, err := configuredProjectType(definition, current.TypeID)
			if err != nil {
				return err
			}
			validated, err := validatePresetValues(ctx, access, definition, kind, input.Values)
			if err != nil {
				return err
			}
			patch.Values = validated
			probe := workitembiz.Record{TypeID: current.TypeID, Values: current.Values}
			fieldAccess, err = access.loadCopyFieldAccess(ctx, probe, kind)
			if err != nil {
				return err
			}
		}

		next, changed := patch.Apply(current, access.admin, fieldAccess)
		if next.Name != current.Name {
			if err := requireUniquePresetName(ctx, tx, actor.TenantID(), projectID, current.TypeID, next.Name, current.ID); err != nil {
				return err
			}
		}
		saved := current
		if changed {
			rawValues, err := workitemmodel.EncodePresetValues(next.Values)
			if err != nil {
				return err
			}
			saved, err = workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `UPDATE record_presets
				SET name = $5, description = $6, title = $7, attributes = $8::jsonb,
					revision = revision + 1, updated_at = GREATEST(updated_at, statement_timestamp())
				WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3::uuid, $4)
				RETURNING `+recordPresetReturning,
				actor.TenantID(), projectID, current.ID, input.Revision, next.Name, next.Description, next.Title, string(rawValues)))
			if errors.Is(err, sql.ErrNoRows) {
				return workitemmodel.StaleRecordPresetRevision()
			}
			if err != nil {
				return err
			}
			if err := s.appendRecordPresetEvent(ctx, tx, actor, projectID, recordPresetUpdatedEvent, saved); err != nil {
				return err
			}
		}

		updated, err = access.projectPresetValues(ctx, saved)
		return err
	})
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return updated, nil
}

func (s *Service) DeleteRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if err := workitemmodel.ValidatePositiveRevision(revision); err != nil {
		return err
	}
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordPresetWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		current, err := access.loadMutableRecordPreset(ctx, presetID, revision)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM record_presets
			WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3::uuid, $4)`,
			actor.TenantID(), projectID, current.ID, revision)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return workitemmodel.StaleRecordPresetRevision()
		}
		return s.appendRecordPresetEvent(ctx, tx, actor, projectID, recordPresetDeletedEvent, current)
	})
}

func (s *Service) applyRecordPresetToCreateInput(ctx context.Context, access recordAccess, configRevision int64,
	input workitembiz.CreateWorkItemInput,
) (workitembiz.CreateWorkItemInput, error) {
	preset, _, err := access.loadRecordPresetForWrite(ctx, input.PresetID, invalid("record_preset_not_found", "工作项预设不存在或无法访问"))
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	cfg, err := access.presetCopyContext(ctx, workitembiz.Record{TypeID: preset.TypeID, Values: preset.Values}, configRevision)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	return preset.ApplyTo(input, cfg)
}

func (access recordAccess) presetCopyContext(ctx context.Context, source workitembiz.Record, revision int64) (workitemmodel.RecordCopyContext, error) {
	var cfg workitemmodel.RecordCopyContext
	cfg.Admin = access.admin
	var err error
	cfg.Definition, err = access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return cfg, err
	}
	cfg.Kind, err = configuredProjectType(cfg.Definition, source.TypeID)
	if err != nil {
		return cfg, err
	}
	cfg.ActiveMembers, err = loadActiveProjectMembersForCopy(ctx, access.tx, access.actor.TenantID(), access.projectID, cfg.Definition, []workitembiz.Record{source})
	if err != nil {
		return cfg, err
	}
	cfg.FieldAccess, err = access.loadCopyFieldAccess(ctx, source, cfg.Kind)
	return cfg, err
}

// Definition drops the type in this transaction, so no preset can outlive it.
func DeleteRecordPresetsForTypeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_presets
		WHERE (tenant_id, project_id, type_id) = ($1, $2, $3)`, tenantID, projectID, typeID)
	return err
}
