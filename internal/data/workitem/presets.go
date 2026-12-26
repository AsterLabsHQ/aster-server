package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	recordPresetCreatedEvent = "project.record_preset_created"
	recordPresetUpdatedEvent = "project.record_preset_updated"
	recordPresetDeletedEvent = "project.record_preset_deleted"

	// 100-rune UTF-8 or JSON-escaped names expand past 512 bytes once base64-encoded.
	maxRecordPresetCursorBytes = 1024
	// Match the HTTP record-value body limit so hidden+public merges stay bounded.
	maxRecordPresetValuesBytes = 1 << 18

	recordPresetSummaryColumns = `p.id::text, p.type_id, p.name, p.description, p.title, p.revision,
		p.created_by_member_id, p.created_at, p.updated_at`
	recordPresetColumns = recordPresetSummaryColumns + `, p.attributes`
)

type recordPresetCursor struct {
	Scope   string `json:"scope"`
	SortKey string `json:"k"`
	ID      string `json:"id"`
}

func normalizePresetName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return "", invalid("invalid_preset_name", "预设名称应为 1 至 100 个字符")
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > workitembiz.MaxRecordPresetNameRunes {
		return "", invalid("invalid_preset_name", "预设名称应为 1 至 100 个字符")
	}
	return name, nil
}

func normalizePresetDescription(value string) (string, error) {
	desc := strings.TrimSpace(value)
	if !utf8.ValidString(desc) || strings.ContainsRune(desc, 0) {
		return "", invalid("invalid_preset_description", "预设说明最多 1000 个字符")
	}
	if utf8.RuneCountInString(desc) > workitembiz.MaxRecordPresetDescRunes {
		return "", invalid("invalid_preset_description", "预设说明最多 1000 个字符")
	}
	return desc, nil
}

func normalizePresetTitle(value string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", invalid("invalid_title", "标题应为 1 至 200 个字符")
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	return workitemmodel.NormalizeTitle(trimmed)
}

func parseRecordPresetPagination(query workitembiz.RecordPresetListQuery, actor workitembiz.Actor, projectID string) (int, recordPresetCursor, error) {
	if query.TypeID != "" && !workitembiz.ConfigIdentifier.MatchString(query.TypeID) {
		return 0, recordPresetCursor{}, invalid("invalid_identifier", "工作项类型标识无效")
	}
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return 0, recordPresetCursor{}, err
	}
	scopeBytes, err := json.Marshal([]string{"record_presets", actor.TenantID(), actor.MemberID(), projectID, query.TypeID})
	if err != nil {
		return 0, recordPresetCursor{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if query.Cursor == "" {
		return limit, recordPresetCursor{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "预设分页标识无效")
	if len(query.Cursor) > maxRecordPresetCursorBytes {
		return 0, recordPresetCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(query.Cursor)
	var pos recordPresetCursor
	if err != nil || json.Unmarshal(raw, &pos) != nil || pos.Scope != scope ||
		!workitembiz.ValidWorkItemID(pos.ID) || pos.SortKey == "" || strings.ContainsRune(pos.SortKey, 0) {
		return 0, recordPresetCursor{}, invalidCursor
	}
	return limit, pos, nil
}

func encodeRecordPresetCursor(scope, sortKey, id string) (string, error) {
	encoded, err := json.Marshal(recordPresetCursor{Scope: scope, SortKey: sortKey, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodePresetValues(raw []byte) (map[string]json.RawMessage, error) {
	values := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return values, nil
	}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]json.RawMessage{}
	}
	return values, nil
}

func scanRecordPreset(row scanner) (workitembiz.RecordPreset, error) {
	var item workitembiz.RecordPreset
	var rawValues []byte
	if err := row.Scan(
		&item.ID, &item.TypeID, &item.Name, &item.Description, &item.Title,
		&item.Revision, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt, &rawValues,
	); err != nil {
		return item, err
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	var err error
	item.Values, err = decodePresetValues(rawValues)
	return item, err
}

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
	cleaned := make(map[string]json.RawMessage, len(values))
	members := make(map[string]struct{})
	for _, id := range slices.Sorted(maps.Keys(values)) {
		raw := values[id]
		field, exists := fields[id]
		if !exists {
			return nil, unknownRecordField()
		}
		if field.Kind == formulaFieldKind {
			return nil, access.describeFieldError(ctx, probe, nil, atFields(readOnlyFormula(), id))
		}
		if field.Kind == attachmentFieldKind {
			return nil, access.describeFieldError(ctx, probe, nil, atFields(invalid("preset_field_unsupported", "预设不支持附件字段"), id))
		}
		if recordValueCleared(raw) {
			continue
		}
		// Presets may leave required fields empty; creation enforces them later.
		relaxed := field
		relaxed.Required = false
		if err := validateRecordFieldValueChange(relaxed, nil, raw); err != nil {
			return nil, access.describeFieldError(ctx, probe, nil, atFields(err, id))
		}
		collectNewFieldMembers(members, field, nil, raw)
		cleaned[id] = raw
	}
	if err := validateNewFieldMembers(ctx, access.tx, access.actor.TenantID(), access.projectID, members); err != nil {
		return nil, err
	}
	return cleaned, nil
}

// ListRecordPresets lists presets for types the caller can read, ordered by name without field values.
func (s *Service) ListRecordPresets(ctx context.Context, actor workitembiz.Actor, projectID string, query workitembiz.RecordPresetListQuery) (workitembiz.RecordPresetPage, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPresetPage{}, applicationOperationForbidden()
	}
	limit, cursor, err := parseRecordPresetPagination(query, actor, projectID)
	if err != nil {
		return workitembiz.RecordPresetPage{}, err
	}
	page := workitembiz.RecordPresetPage{Items: []workitembiz.RecordPresetSummary{}}
	type presetListRow struct {
		summary workitembiz.RecordPresetSummary
		sortKey string
	}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		if revision == 0 {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+recordPresetSummaryColumns+`, lower(p.name)
			FROM record_presets p
			JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
			WHERE (p.tenant_id, p.project_id) = ($1, $2)
			  AND ($5::text = '' OR p.type_id = $5)
			  AND ($4::boolean OR cardinality(kind.read_group_ids) = 0 OR `+
			authzsql.ActivePermissionGroup(
				authzsql.Column(authzsql.Table("kind"), "tenant_id"),
				authzsql.Column(authzsql.Table("kind"), "project_id"),
				authzsql.Param(3),
				authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`)
			  AND ($6::uuid IS NULL OR (lower(p.name) COLLATE "C", p.id) > ($7::text COLLATE "C", $6::uuid))
			ORDER BY lower(p.name) COLLATE "C", p.id
			LIMIT $8`,
			actor.TenantID(), projectID, access.memberID(), access.admin,
			query.TypeID, sql.NullString{String: cursor.ID, Valid: cursor.ID != ""}, cursor.SortKey, limit+1)
		scanned, err := scanRows(rows, err, func(row scanner) (presetListRow, error) {
			var entry presetListRow
			err := row.Scan(
				&entry.summary.ID, &entry.summary.TypeID, &entry.summary.Name, &entry.summary.Description,
				&entry.summary.Title, &entry.summary.Revision, &entry.summary.CreatedBy,
				&entry.summary.CreatedAt, &entry.summary.UpdatedAt, &entry.sortKey,
			)
			entry.summary.CreatedAt = entry.summary.CreatedAt.UTC()
			entry.summary.UpdatedAt = entry.summary.UpdatedAt.UTC()
			return entry, err
		})
		if err != nil {
			return err
		}
		hasMore := len(scanned) > limit
		if hasMore {
			scanned = scanned[:limit]
		}
		items := make([]workitembiz.RecordPresetSummary, len(scanned))
		for i, entry := range scanned {
			items[i] = entry.summary
		}
		page.Items = items
		if hasMore {
			last := scanned[limit-1]
			page.NextCursor, err = encodeRecordPresetCursor(cursor.Scope, last.sortKey, last.summary.ID)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordPresetPage{}, err
	}
	return page, nil
}

// GetRecordPreset returns one preset with only the field values the caller can read.
func (s *Service) GetRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string) (workitembiz.RecordPreset, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPreset{}, applicationOperationForbidden()
	}
	var result workitembiz.RecordPreset
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		if !workitembiz.ValidWorkItemID(presetID) {
			return missing("record_preset_not_found", "工作项预设不存在或无法访问")
		}
		item, err := scanRecordPreset(tx.QueryRowContext(ctx, `SELECT `+recordPresetColumns+`
			FROM record_presets p
			JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
			WHERE (p.tenant_id, p.project_id, p.id) = ($1, $2, $3::uuid)
			  AND ($5::boolean OR cardinality(kind.read_group_ids) = 0 OR `+
			authzsql.ActivePermissionGroup(
				authzsql.Column(authzsql.Table("kind"), "tenant_id"),
				authzsql.Column(authzsql.Table("kind"), "project_id"),
				authzsql.Param(4),
				authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`)`,
			actor.TenantID(), projectID, presetID, access.memberID(), access.admin))
		if errors.Is(err, sql.ErrNoRows) {
			return missing("record_preset_not_found", "工作项预设不存在或无法访问")
		}
		if err != nil {
			return err
		}
		result, err = access.projectPresetValues(ctx, item)
		return err
	})
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	return result, nil
}

// CreateRecordPreset creates a preset from explicit values or by copying eligible values from an existing work item.
func (s *Service) CreateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.CreateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPreset{}, applicationOperationForbidden()
	}
	name, err := normalizePresetName(input.Name)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	description, err := normalizePresetDescription(input.Description)
	if err != nil {
		return workitembiz.RecordPreset{}, err
	}
	direct := input.TypeID != ""
	fromSource := input.SourceRecordID != ""
	if direct == fromSource {
		return workitembiz.RecordPreset{}, invalid("invalid_preset", "创建工作项预设须指定工作项类型或来源工作项之一")
	}
	var title string
	if direct {
		if !workitembiz.ConfigIdentifier.MatchString(input.TypeID) {
			return workitembiz.RecordPreset{}, invalid("unknown_type", "请选择当前项目的工作项类型")
		}
		title, err = normalizePresetTitle(input.Title)
		if err != nil {
			return workitembiz.RecordPreset{}, err
		}
	} else if input.Title != "" || input.Values != nil {
		return workitembiz.RecordPreset{}, invalid("invalid_preset", "从现有工作项创建预设时不能同时提交标题或字段值")
	}

	var created workitembiz.RecordPreset
	// Lock tenant, member identities, and project in canonical order before inserting rows referencing tenant_members.
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)

		var typeID string
		var values map[string]json.RawMessage
		if direct {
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
			typeID = input.TypeID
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
			definition, err := access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
			if err != nil {
				return err
			}
			kind, err := configuredProjectType(definition, source.TypeID)
			if err != nil {
				return err
			}
			activeMembers, err := loadActiveProjectMembersForCopy(ctx, tx, actor.TenantID(), projectID, definition, []workitembiz.Record{source})
			if err != nil {
				return err
			}
			fieldAccess, err := access.loadCopyFieldAccess(ctx, source, kind)
			if err != nil {
				return err
			}
			plan := planRecordCopy(source, recordCopyContext{
				definition:    definition,
				kind:          kind,
				admin:         access.admin,
				fieldAccess:   fieldAccess,
				activeMembers: activeMembers,
			})
			typeID = source.TypeID
			title = plan.input.Title
			values = plan.input.Values
		}
		if values == nil {
			values = map[string]json.RawMessage{}
		}

		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id) = ($1, $2)`,
			actor.TenantID(), projectID).Scan(&count); err != nil {
			return err
		}
		if count >= workitembiz.MaxRecordPresetsPerProject {
			return conflict("record_preset_limit_exceeded", "每个项目最多保存 200 个工作项预设")
		}
		if err := requireUniquePresetName(ctx, tx, actor.TenantID(), projectID, typeID, name, ""); err != nil {
			return err
		}

		rawValues, err := json.Marshal(values)
		if err != nil {
			return err
		}
		if len(rawValues) > maxRecordPresetValuesBytes {
			return invalid("invalid_fields", "预设字段值总大小超出限制")
		}
		id, err := newSystemID()
		if err != nil {
			return err
		}
		created, err = scanRecordPreset(tx.QueryRowContext(ctx, `INSERT INTO record_presets (
			tenant_id, project_id, id, type_id, name, description, title, attributes,
			revision, created_by_member_id, created_at, updated_at
		) VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8::jsonb, 1, $9, statement_timestamp(), statement_timestamp())
		RETURNING id::text, type_id, name, description, title, revision, created_by_member_id, created_at, updated_at, attributes`,
			actor.TenantID(), projectID, id, typeID, name, description, title, string(rawValues), actor.MemberID()))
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
	var item workitembiz.RecordPreset
	var rawValues, rawPolicy, rawGroups []byte
	err := access.tx.QueryRowContext(ctx, `SELECT `+recordPresetColumns+`, kind.action_policy, to_jsonb(kind.read_group_ids)
		FROM record_presets p
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
		WHERE (p.tenant_id, p.project_id, p.id) = ($1, $2, $3::uuid)`,
		access.actor.TenantID(), access.projectID, presetID).Scan(
		&item.ID, &item.TypeID, &item.Name, &item.Description, &item.Title,
		&item.Revision, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt,
		&rawValues, &rawPolicy, &rawGroups,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, notFoundErr
	}
	if err != nil {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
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
	item.Values, err = decodePresetValues(rawValues)
	if err != nil {
		return workitembiz.RecordPreset{}, configmodel.WorkItemActionPolicy{}, err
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
		if current.CreatedBy != access.actor.MemberID() {
			return workitembiz.RecordPreset{}, forbidden("record_preset_forbidden", "仅预设创建者或项目管理员可修改或删除此预设")
		}
	}
	if current.Revision != revision {
		return workitembiz.RecordPreset{}, conflict("stale_revision", "工作项预设已更新，请刷新后重试")
	}
	return current, nil
}

// UpdateRecordPreset updates a preset under optimistic revision concurrency, preserving values hidden from the caller.
func (s *Service) UpdateRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, input workitembiz.UpdateRecordPresetInput) (workitembiz.RecordPreset, error) {
	if actor.IsApplication() {
		return workitembiz.RecordPreset{}, applicationOperationForbidden()
	}
	if input.Revision < 1 {
		return workitembiz.RecordPreset{}, invalid("invalid_revision", "修订号须为正整数")
	}
	if input.Name == nil && input.Description == nil && input.Title == nil && input.Values == nil {
		return workitembiz.RecordPreset{}, invalid("invalid_update", "请至少提供一个要更新的预设字段")
	}
	var nextName, nextDescription, nextTitle string
	var err error
	if input.Name != nil {
		nextName, err = normalizePresetName(*input.Name)
		if err != nil {
			return workitembiz.RecordPreset{}, err
		}
	}
	if input.Description != nil {
		nextDescription, err = normalizePresetDescription(*input.Description)
		if err != nil {
			return workitembiz.RecordPreset{}, err
		}
	}
	if input.Title != nil {
		nextTitle, err = normalizePresetTitle(*input.Title)
		if err != nil {
			return workitembiz.RecordPreset{}, err
		}
	}

	var updated workitembiz.RecordPreset
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)

		current, err := access.loadMutableRecordPreset(ctx, presetID, input.Revision)
		if err != nil {
			return err
		}

		name, description, title := current.Name, current.Description, current.Title
		if input.Name != nil {
			name = nextName
		}
		if input.Description != nil {
			description = nextDescription
		}
		if input.Title != nil {
			title = nextTitle
		}
		values := current.Values
		var addedValues bool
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
			addedValues = len(validated) > 0
			merged := make(map[string]json.RawMessage, len(validated))
			if !access.admin && len(current.Values) > 0 {
				probe := workitembiz.Record{TypeID: current.TypeID, Values: current.Values}
				policies, err := access.fieldPoliciesFor(ctx, current.TypeID, mapKeys(current.Values))
				if err != nil {
					return err
				}
				// Lock read groups in sorted field order so concurrent revocation cannot wipe hidden values.
				for _, fieldID := range slices.Sorted(maps.Keys(current.Values)) {
					raw := current.Values[fieldID]
					policy, exists := policies[fieldID]
					if !exists {
						merged[fieldID] = raw
						continue
					}
					readable, err := access.allowsRecordField(ctx, probe, policy.read, access.writing)
					if err != nil {
						return err
					}
					if !readable {
						merged[fieldID] = raw
					}
				}
			}
			for fieldID, raw := range validated {
				merged[fieldID] = raw
			}
			values = merged
		}

		if input.Name != nil {
			if err := requireUniquePresetName(ctx, tx, actor.TenantID(), projectID, current.TypeID, name, current.ID); err != nil {
				return err
			}
		}

		saved := current
		if name != current.Name || description != current.Description || title != current.Title ||
			!maps.EqualFunc(current.Values, values, jsonValuesEqual) {
			rawValues, err := json.Marshal(values)
			if err != nil {
				return err
			}
			if addedValues && len(rawValues) > maxRecordPresetValuesBytes {
				return invalid("invalid_fields", "预设字段值总大小超出限制")
			}
			saved, err = scanRecordPreset(tx.QueryRowContext(ctx, `UPDATE record_presets
				SET name = $5, description = $6, title = $7, attributes = $8::jsonb,
					revision = revision + 1, updated_at = GREATEST(updated_at, statement_timestamp())
				WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3::uuid, $4)
				RETURNING id::text, type_id, name, description, title, revision, created_by_member_id, created_at, updated_at, attributes`,
				actor.TenantID(), projectID, current.ID, input.Revision, name, description, title, string(rawValues)))
			if errors.Is(err, sql.ErrNoRows) {
				return conflict("stale_revision", "工作项预设已更新，请刷新后重试")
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

// DeleteRecordPreset removes one preset under optimistic revision concurrency.
func (s *Service) DeleteRecordPreset(ctx context.Context, actor workitembiz.Actor, projectID, presetID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if revision < 1 {
		return invalid("invalid_revision", "修订号须为正整数")
	}
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", false, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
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
			return conflict("stale_revision", "工作项预设已更新，请刷新后重试")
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
	if preset.TypeID != input.TypeID {
		return workitembiz.CreateWorkItemInput{}, invalid("record_preset_type_mismatch", "所选预设不属于当前工作项类型")
	}
	if input.Title == "" {
		input.Title = preset.Title
	}
	title, err := workitemmodel.NormalizeTitle(input.Title)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	input.Title = title

	if len(preset.Values) == 0 {
		input.PresetID = ""
		return input, nil
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	kind, err := configuredProjectType(definition, input.TypeID)
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	currentFields := projectTypeFields(definition, kind)
	activeMembers, err := loadActiveProjectMembersForCopy(ctx, access.tx, access.actor.TenantID(), access.projectID,
		definition, []workitembiz.Record{{TypeID: input.TypeID, Values: preset.Values}})
	if err != nil {
		return workitembiz.CreateWorkItemInput{}, err
	}
	var policies map[string]recordFieldAccess
	if !access.admin {
		policies, err = access.fieldPoliciesFor(ctx, input.TypeID, mapKeys(preset.Values))
		if err != nil {
			return workitembiz.CreateWorkItemInput{}, err
		}
	}
	createProbe := workitembiz.Record{TypeID: input.TypeID}
	merged := maps.Clone(input.Values)
	if merged == nil {
		merged = make(map[string]json.RawMessage, len(preset.Values))
	}
	for _, fieldID := range slices.Sorted(maps.Keys(preset.Values)) {
		if _, supplied := input.Values[fieldID]; supplied {
			continue
		}
		raw := preset.Values[fieldID]
		if len(raw) == 0 || recordValueCleared(raw) {
			continue
		}
		field, bound := currentFields[fieldID]
		if !bound || field.Kind == formulaFieldKind || field.Kind == attachmentFieldKind {
			continue
		}
		if !access.admin {
			policy, exists := policies[fieldID]
			if !exists {
				continue
			}
			// Match copyRecord: fields the caller cannot both read and write are omitted.
			allowed, err := access.allowsRecordFieldWrite(ctx, createProbe, policy, access.writing)
			if err != nil {
				return workitembiz.CreateWorkItemInput{}, err
			}
			if !allowed {
				continue
			}
		}
		if sanitized, keep, _ := sanitizeCopyFieldValue(field, raw, activeMembers); keep {
			merged[fieldID] = sanitized
		}
	}
	input.Values = merged
	input.PresetID = ""
	return input, nil
}
