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
	if s.projectEvents == nil {
		return errors.New("workitem project event writer is required")
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType,
		ProjectEventResource{Type: "record_preset", ID: preset.ID, Revision: preset.Revision},
		map[string]any{"presetId": preset.ID, "typeId": preset.TypeID, "name": preset.Name})
}

// The project lock serializes the cap, name checks and revision checks with publication.
func (s *Service) writeRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, permission string, run func(recordAccess, int64) error) error {
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, revision int64) error {
		if _, err := recordAuthorizationContext(tx, actor, projectID, permission); err != nil {
			return err
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)
		return run(access, revision)
	})
}

func (access recordAccess) validatePresetValues(ctx context.Context, revision int64, typeID string, values map[string]json.RawMessage) error {
	if len(values) == 0 {
		return nil
	}
	probe := workitembiz.Record{TypeID: typeID}
	if err := access.checkFieldWrites(ctx, probe, values); err != nil {
		return err
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return err
	}
	members, err := workitemmodel.ValidatePresetValues(definition, kind, values)
	if err != nil {
		return access.describeFieldError(ctx, probe, nil, err)
	}
	return access.facts.validateNewFieldMembers(ctx, access.tx, access.actor.TenantID(), access.projectID, members)
}

func (access recordAccess) presetCopyContext(ctx context.Context, revision int64, source workitembiz.Record) (workitemmodel.RecordCopyContext, error) {
	var cfg workitemmodel.RecordCopyContext
	cfg.Admin = access.admin
	if len(source.Values) == 0 {
		return cfg, nil
	}
	tenantID := access.actor.TenantID()
	var err error
	cfg.Definition, err = access.projectDefinitions.load(ctx, access.tx, tenantID, access.projectID, revision)
	if err != nil {
		return cfg, err
	}
	cfg.Kind, err = configuredProjectType(cfg.Definition, source.TypeID)
	if err != nil {
		return cfg, err
	}
	cfg.FieldAccess, err = access.loadCopyFieldAccess(ctx, source, cfg.Kind)
	if err != nil {
		return cfg, err
	}
	cfg.ActiveMembers, err = loadActiveProjectMembersForCopy(ctx, access.tx, tenantID, access.projectID, cfg.Definition, []workitembiz.Record{source})
	return cfg, err
}

func (access recordAccess) prepareRecordPreset(ctx context.Context, revision int64, input workitembiz.CreateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if input.SourceRecordID == "" {
		if err := access.loadCreatableRecordType(ctx, input.TypeID, true); err != nil {
			return workitembiz.RecordPreset{}, err
		}
		if err := access.validatePresetValues(ctx, revision, input.TypeID, input.Values); err != nil {
			return workitembiz.RecordPreset{}, err
		}
		return workitembiz.RecordPreset{
			TypeID: input.TypeID, Name: input.Name, Description: input.Description, Title: input.Title, Values: input.Values,
		}, nil
	}
	if err := access.lockRecordForCopy(ctx, input.SourceRecordID); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if err := access.requireRecordVisibility(ctx, input.SourceRecordID, false); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	source, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, input.SourceRecordID)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if err := access.loadCreatableRecordType(ctx, source.TypeID, true); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	cfg, err := access.presetCopyContext(ctx, revision, source)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return input.FromSource(source, cfg), nil
}

func (s *Service) CreateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.CreateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if err := workitemmodel.RequirePresetMember(actor); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	input, err := input.Normalize()
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	var created workitembiz.RecordPreset
	err = s.writeRecordPreset(ctx, actor, projectID, "work_item_preset.create", func(access recordAccess, revision int64) error {
		preset, err := access.prepareRecordPreset(ctx, revision, input)
		if err != nil {
			return err
		}
		tx := access.tx
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id) = ($1, $2)`,
			actor.TenantID(), projectID).Scan(&count); err != nil {
			return err
		}
		if err := workitemmodel.RequirePresetCapacity(count); err != nil {
			return err
		}
		if err := requireUniquePresetName(ctx, tx, actor.TenantID(), projectID, preset.TypeID, preset.Name, ""); err != nil {
			return err
		}
		rawValues, err := preset.EncodeValues()
		if err != nil {
			return err
		}
		id, err := newSystemID()
		if err != nil {
			return err
		}
		created, err = workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `INSERT INTO record_presets AS p (
			tenant_id, project_id, id, type_id, name, description, title, attributes, created_by_member_id
		) VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8::jsonb, $9)
		RETURNING `+workitemtx.RecordPresetColumns,
			actor.TenantID(), projectID, id, preset.TypeID, preset.Name, preset.Description, preset.Title, string(rawValues), actor.MemberID()))
		if err != nil {
			return err
		}
		// JSONB can expand numbers written in exponent notation.
		if _, err := created.EncodeValues(); err != nil {
			return err
		}
		if err := s.appendRecordPresetEvent(ctx, tx, actor, projectID, recordPresetCreatedEvent, created); err != nil {
			return err
		}
		created, err = access.projectPresetValues(ctx, created)
		return err
	})
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return created, nil
}

func (access recordAccess) loadRecordPreset(ctx context.Context, presetID string, notFoundErr error) (workitembiz.RecordPreset, configmodel.WorkItemActionPolicy, error) {
	var policy configmodel.WorkItemActionPolicy
	if !workitembiz.ValidWorkItemID(presetID) {
		return workitembiz.RecordPreset{}, policy, notFoundErr
	}
	var rawPolicy, rawGroups []byte
	item, err := workitemtx.ScanRecordPreset(access.tx.QueryRowContext(ctx, `SELECT `+workitemtx.RecordPresetColumns+`, kind.action_policy, to_jsonb(kind.read_group_ids)
		FROM record_presets p
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
		WHERE (p.tenant_id, p.project_id, p.id) = ($1, $2, $3::uuid)`,
		access.actor.TenantID(), access.projectID, presetID), &rawPolicy, &rawGroups)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordPreset{}, policy, notFoundErr
	}
	if err != nil {
		return workitembiz.RecordPreset{}, policy, err
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return workitembiz.RecordPreset{}, policy, err
	}
	allowed, err := access.canReadTypeGroups(ctx, groups, access.writing)
	if err != nil {
		return workitembiz.RecordPreset{}, policy, err
	}
	if !allowed {
		return workitembiz.RecordPreset{}, policy, notFoundErr
	}
	if len(rawPolicy) > 0 {
		if err := json.Unmarshal(rawPolicy, &policy); err != nil {
			return workitembiz.RecordPreset{}, policy, err
		}
	}
	return item, policy, nil
}

func (access recordAccess) loadMutableRecordPreset(ctx context.Context, presetID string, revision int64) (workitembiz.RecordPreset, error) {
	current, policy, err := access.loadRecordPreset(ctx, presetID, missing("record_preset_not_found", "工作项预设不存在或无法访问"))
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	canCreate, err := access.allowsCreateAction(ctx, policy.Create, true)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if err := current.RequireMutation(access.memberID(), access.admin, canCreate, revision); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return current, nil
}

func (s *Service) UpdateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, input workitembiz.UpdateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if err := workitemmodel.RequirePresetMember(actor); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	input, err := input.Normalize()
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	var updated workitembiz.RecordPreset
	err = s.writeRecordPreset(ctx, actor, projectID, "work_item_preset.update", func(access recordAccess, revision int64) error {
		current, err := access.loadMutableRecordPreset(ctx, presetID, input.Revision)
		if err != nil {
			return err
		}
		var readable map[string]bool
		probe := workitembiz.Record{TypeID: current.TypeID, Values: current.Values}
		if input.Values != nil && len(current.Values) != 0 {
			readable, err = access.readableRecordFieldIDsWithLock(ctx, probe, true)
			if err != nil {
				return err
			}
		}
		plan := current.PlanUpdate(input, access.admin, readable)
		next := plan.Next
		if plan.Changed {
			if err := access.validatePresetValues(ctx, revision, current.TypeID, plan.Assignments); err != nil {
				return err
			}
			if err := access.checkFieldWrites(ctx, probe, plan.Removals); err != nil {
				return err
			}
			next, err = s.saveRecordPreset(ctx, access, current, next)
			if err != nil {
				return err
			}
		}
		updated, err = access.projectPresetValues(ctx, next)
		return err
	})
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return updated, nil
}

func (s *Service) saveRecordPreset(ctx context.Context, access recordAccess, current, next workitembiz.RecordPreset) (workitembiz.RecordPreset, error) {
	tenantID, projectID, tx := access.actor.TenantID(), access.projectID, access.tx
	if next.Name != current.Name {
		if err := requireUniquePresetName(ctx, tx, tenantID, projectID, next.TypeID, next.Name, next.ID); err != nil {
			return workitembiz.RecordPreset{}, err
		}
	}
	rawValues, err := next.EncodeValues()
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	saved, err := workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `UPDATE record_presets AS p
		SET name = $5, description = $6, title = $7, attributes = $8::jsonb,
			revision = revision + 1, updated_at = GREATEST(updated_at, statement_timestamp())
		WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3::uuid, $4)
		RETURNING `+workitemtx.RecordPresetColumns,
		tenantID, projectID, next.ID, next.Revision, next.Name, next.Description, next.Title, string(rawValues)))
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordPreset{}, workitemmodel.StalePresetRevision()
	}
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if _, err := saved.EncodeValues(); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	if err := s.appendRecordPresetEvent(ctx, tx, access.actor, projectID, recordPresetUpdatedEvent, saved); err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return saved, nil
}

func (s *Service) DeleteRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, revision int64) error {
	if err := workitemmodel.RequirePresetMember(actor); err != nil {
		return err
	}
	if err := workitemmodel.ValidatePresetRevision(revision); err != nil {
		return err
	}
	return s.writeRecordPreset(ctx, actor, projectID, "work_item_preset.delete", func(access recordAccess, _ int64) error {
		current, err := access.loadMutableRecordPreset(ctx, presetID, revision)
		if err != nil {
			return err
		}
		res, err := access.tx.ExecContext(ctx, `DELETE FROM record_presets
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
			return workitemmodel.StalePresetRevision()
		}
		return s.appendRecordPresetEvent(ctx, access.tx, actor, projectID, recordPresetDeletedEvent, current)
	})
}

func (access recordAccess) applyRecordPreset(ctx context.Context, revision int64, input workitembiz.CreateWorkItemInput) (workitembiz.CreateWorkItemInput, map[string]json.RawMessage, error) {
	if _, err := recordAuthorizationContext(access.tx, access.actor, access.projectID, "work_item_preset.read"); err != nil {
		return workitembiz.CreateWorkItemInput{}, nil, err
	}
	preset, _, err := access.loadRecordPreset(ctx, input.PresetID, invalid("record_preset_not_found", "工作项预设不存在或无法访问"))
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, nil, err
	}
	probe := workitembiz.Record{TypeID: preset.TypeID, Values: preset.Values}
	cfg, err := access.presetCopyContext(ctx, revision, probe)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, nil, err
	}
	return preset.ApplyToWithInitial(input, cfg)
}
