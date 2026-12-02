package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

const (
	MaxRecordImportBytes        = 10 << 20
	MaxRecordImportRows         = 5000
	MaxRecordImportColumns      = 200
	RecordImportFormatCSV       = "csv"
	RecordImportFormatXLSX      = "xlsx"
	RecordImportSourceOnes      = "ones"
	RecordImportContentTypeCSV  = "text/csv; charset=utf-8"
	RecordImportContentTypeXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

	importColTitle              = "__title"
	importColParent             = "__parent"
	importColAssignees          = "__assignees"
	importColSchedule           = "__schedule"
	importColError              = "__import_error"
	importColID                 = "__id"
	importColType               = "__type"
	importColStatus             = "__status"
	importRelationPrefix        = "__relation."
	importRelationReversePrefix = "__relation_reverse."
	importCrossSpacePrefix      = "__cross_space."
)

type RecordImportColumn struct {
	Index          int    `json:"index"`
	RawHeader      string `json:"rawHeader"`
	LabelHeader    string `json:"labelHeader,omitempty"`
	Target         string `json:"target,omitempty"`
	TargetName     string `json:"targetName,omitempty"`
	TargetKind     string `json:"targetKind,omitempty"`
	Ignored        bool   `json:"ignored,omitempty"`
	Status         string `json:"status"`
	WarningCode    string `json:"warningCode,omitempty"`
	WarningMessage string `json:"warningMessage,omitempty"`
	ErrorCode      string `json:"errorCode,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
}

type RecordImportTemplateColumn struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required,omitempty"`
	Options  []Option `json:"options,omitempty"`
}

type RecordImportTemplateResult struct {
	Content     []byte
	ContentType string
	Filename    string
	Columns     []RecordImportTemplateColumn
}

func ValidRecordImportID(id string) bool {
	return ValidWorkItemID(id)
}

type recordImportTarget struct {
	ID                      string
	Name                    string
	Category                string
	FieldKind               string
	Required                bool
	Writable                bool
	Hidden                  bool
	ReadOnlyReason          string
	ForbiddenReason         string
	Options                 []Option
	Field                   *Field
	Relation                *Relation
	RelationDirection       string
	CrossSpaceField         *ProjectCrossSpaceFieldDefinition
	CrossSpaceRelationID    string
	CrossSpacePeerProjectID string
}

type recordImportSchemaContext struct {
	typeID             string
	kind               ProjectWorkItemType
	definition         ProjectDefinition
	targets            []recordImportTarget
	byID               map[string]recordImportTarget
	byName             map[string][]recordImportTarget
	hierarchyRelations []Relation
}

func (schema recordImportSchemaContext) writableTargets() []recordImportTarget {
	result := make([]recordImportTarget, 0, len(schema.targets))
	for _, target := range schema.targets {
		if target.Writable {
			result = append(result, target)
		}
	}
	return result
}

func (schema recordImportSchemaContext) selfHierarchyRelation() *Relation {
	for i := range schema.hierarchyRelations {
		if schema.hierarchyRelations[i].SourceTypeID == schema.typeID &&
			schema.hierarchyRelations[i].TargetTypeID == schema.typeID {
			return &schema.hierarchyRelations[i]
		}
	}
	return nil
}

func (schema *recordImportSchemaContext) addTarget(target recordImportTarget) {
	if _, exists := schema.byID[target.ID]; exists {
		return
	}
	schema.targets = append(schema.targets, target)
	schema.byID[target.ID] = target
	if target.Name != "" && !target.Hidden {
		schema.byName[target.Name] = append(schema.byName[target.Name], target)
	}
}

func normalizeRecordImportFormat(format string, defaultFormat string) (string, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		return defaultFormat, nil
	}
	if format != RecordImportFormatCSV && format != RecordImportFormatXLSX {
		return "", invalid("invalid_import_format", "文件格式仅支持 xlsx 或 csv")
	}
	return format, nil
}

func loadRecordImportSchemaContext(ctx context.Context, access recordAccess, revision int64, typeID string) (recordImportSchemaContext, error) {
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return recordImportSchemaContext{}, err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return recordImportSchemaContext{}, err
	}
	schema := recordImportSchemaContext{
		typeID:     typeID,
		kind:       kind,
		definition: definition,
		byID:       make(map[string]recordImportTarget),
		byName:     make(map[string][]recordImportTarget),
	}
	for _, rel := range definition.Relations {
		if rel.Hierarchy && rel.TargetTypeID == typeID {
			schema.hierarchyRelations = append(schema.hierarchyRelations, rel)
		}
	}
	schema.addTarget(recordImportTarget{
		ID: importColTitle, Name: recordExportColumnTitles[importColTitle], Category: "builtin",
		FieldKind: "text", Required: true, Writable: true,
	})
	parentTarget := recordImportTarget{
		ID: importColParent, Name: recordExportColumnTitles[importColParent], Category: "builtin",
		FieldKind: "parent", Writable: kind.IsTask || len(schema.hierarchyRelations) > 0,
	}
	if !parentTarget.Writable {
		parentTarget.ReadOnlyReason = "当前工作项类型未配置父子层级关系，无法导入父工作项列"
	}
	schema.addTarget(parentTarget)

	assigneesTarget := recordImportTarget{
		ID: importColAssignees, Name: recordExportColumnTitles[importColAssignees], Category: "builtin",
		FieldKind: "multi_member", Writable: !access.actor.IsApplication(),
	}
	if !assigneesTarget.Writable {
		assigneesTarget.ForbiddenReason = "应用身份在创建工作项时无权指派执行成员"
	}
	schema.addTarget(assigneesTarget)

	schema.addTarget(recordImportTarget{
		ID: importColSchedule, Name: recordExportColumnTitles[importColSchedule], Category: "builtin",
		FieldKind: "schedule", Writable: true,
	})

	fields := projectTypeFields(definition, kind)
	orderedIDs := make([]string, 0, len(kind.FieldBindings))
	seenField := make(map[string]bool, len(kind.FieldBindings))
	formRequired := make(map[string]bool)
	if form := definitionRecordForm(definition, kind.CreateFormID); form != nil {
		for _, item := range form.Fields {
			if _, ok := fields[item.FieldID]; ok && !seenField[item.FieldID] {
				orderedIDs = append(orderedIDs, item.FieldID)
				seenField[item.FieldID] = true
			}
			if item.Required {
				formRequired[item.FieldID] = true
			}
		}
	}
	for _, binding := range kind.FieldBindings {
		if !seenField[binding.FieldID] {
			orderedIDs = append(orderedIDs, binding.FieldID)
			seenField[binding.FieldID] = true
		}
	}
	probe := Record{TypeID: typeID}
	for _, fieldID := range orderedIDs {
		field := fields[fieldID]
		fieldCopy := field
		readGrant := recordFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs}
		writeGrant := recordFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs}
		canRead, err := access.allowsField(ctx, probe, readGrant, access.writing)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		target := recordImportTarget{
			ID:        field.ID,
			Name:      field.Name,
			Category:  "field",
			FieldKind: field.Kind,
			Required:  field.Required || formRequired[field.ID],
			Options:   slices.Clone(field.Options),
			Field:     &fieldCopy,
		}
		if !canRead {
			target.Hidden = true
			target.ForbiddenReason = "当前身份没有该字段的写权限"
			schema.addTarget(target)
			continue
		}
		switch field.Kind {
		case formulaFieldKind:
			target.ReadOnlyReason = "公式字段为自动计算只读字段，不能导入"
		case attachmentFieldKind:
			target.ReadOnlyReason = "附件字段暂不支持通过批量导入写入"
		default:
			canWrite, err := access.allowsField(ctx, probe, writeGrant, access.writing)
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			if !canWrite {
				target.ForbiddenReason = "当前身份没有字段「" + field.Name + "」的写权限"
			} else {
				target.Writable = true
			}
		}
		schema.addTarget(target)
	}

	typesByID := indexBy(definition.Types, func(item ProjectWorkItemType) string { return item.ID })
	for i := range definition.Relations {
		rel := definition.Relations[i]
		if rel.Hierarchy {
			continue
		}
		canReadFilter, err := canReadRelationFilterField(ctx, access, rel)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		if rel.SourceTypeID == typeID {
			relCopy := rel
			peerReadable, err := canReadImportPeerType(ctx, access, typesByID[rel.TargetTypeID])
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			target := recordImportTarget{
				ID:                importRelationPrefix + rel.ID,
				Name:              rel.Name,
				Category:          "relation",
				FieldKind:         "relation",
				Writable:          canReadFilter && peerReadable,
				Hidden:            !canReadFilter || !peerReadable,
				Relation:          &relCopy,
				RelationDirection: "forward",
			}
			if !target.Writable {
				target.ForbiddenReason = "当前身份无权写入此关联列"
			}
			schema.addTarget(target)
		}
		if rel.TargetTypeID == typeID {
			relCopy := rel
			peerReadable, err := canReadImportPeerType(ctx, access, typesByID[rel.SourceTypeID])
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			target := recordImportTarget{
				ID:                importRelationReversePrefix + rel.ID,
				Name:              rel.ReverseName,
				Category:          "relation",
				FieldKind:         "relation",
				Writable:          canReadFilter && peerReadable,
				Hidden:            !canReadFilter || !peerReadable,
				Relation:          &relCopy,
				RelationDirection: "reverse",
			}
			if !target.Writable {
				target.ForbiddenReason = "当前身份无权写入此关联列"
			}
			schema.addTarget(target)
		}
	}

	if len(kind.CrossSpaceFields) > 0 {
		snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, kind.ID)
		relIDs := make([]string, 0, len(bindings))
		for _, id := range bindings {
			if id != "" {
				relIDs = append(relIDs, id)
			}
		}
		activePeerProjects, err := loadActiveCrossSpaceRelationPeers(ctx, access, relIDs)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		for i := range kind.CrossSpaceFields {
			csField := kind.CrossSpaceFields[i]
			if !slices.Contains(csField.Contexts, crossSpaceFieldCreate) {
				continue
			}
			csCopy := csField
			relID := bindings[csField.ID]
			peerProjectID := activePeerProjects[relID]
			target := recordImportTarget{
				ID:                      importCrossSpacePrefix + csField.ID,
				Name:                    csField.Name,
				Category:                "cross_space_field",
				FieldKind:               "cross_space_relation",
				Required:                csField.RequiredOnCreate,
				CrossSpaceField:         &csCopy,
				CrossSpaceRelationID:    relID,
				CrossSpacePeerProjectID: peerProjectID,
			}
			if relID != "" && peerProjectID != "" {
				target.Writable = true
			} else {
				target.ReadOnlyReason = "跨空间关联字段尚未绑定有效关系，无法导入"
			}
			schema.addTarget(target)
		}
	}

	for _, id := range []string{importColID, importColType, importColStatus} {
		schema.addTarget(recordImportTarget{
			ID:             id,
			Name:           recordExportColumnTitles[id],
			Category:       "readonly_builtin",
			FieldKind:      "readonly",
			Writable:       false,
			ReadOnlyReason: "系统只读列不能导入",
		})
	}

	schema.addTarget(recordImportTarget{
		ID:        importColError,
		Name:      "错误说明",
		Category:  "annotation",
		FieldKind: "annotation",
		Writable:  false,
	})
	return schema, nil
}

func canReadImportPeerType(ctx context.Context, access recordAccess, peer ProjectWorkItemType) (bool, error) {
	if peer.ID == "" {
		return false, nil
	}
	if access.admin {
		return true, nil
	}
	if access.actor.IsApplication() && peer.Visibility == participantsRecordVisibility {
		return false, nil
	}
	return access.canReadTypeGroups(ctx, peer.ReadGroupIDs, access.writing)
}

func canReadRelationFilterField(ctx context.Context, access recordAccess, rel Relation) (bool, error) {
	if access.admin || rel.TargetFieldID == "" {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, rel.TargetTypeID)
	if err != nil {
		return false, err
	}
	policy, exists := fields[rel.TargetFieldID]
	if !exists {
		return false, nil
	}
	return access.allowsField(ctx, Record{TypeID: rel.TargetTypeID}, policy.read, access.writing)
}

func loadActiveCrossSpaceRelationPeers(ctx context.Context, access recordAccess, relationIDs []string) (map[string]string, error) {
	if len(relationIDs) == 0 {
		return map[string]string{}, nil
	}
	type pair struct {
		relationID    string
		peerProjectID string
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (pair, error) {
		var p pair
		err := row.Scan(&p.relationID, &p.peerProjectID)
		return p, err
	}, `SELECT id, CASE WHEN source_project_id = $2 THEN target_project_id ELSE source_project_id END
		FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND id = ANY($3::text[])
			AND (source_project_id = $2 OR target_project_id = $2)`,
		access.actor.TenantID, access.projectID, relationIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(items))
	for _, item := range items {
		result[item.relationID] = item.peerProjectID
	}
	return result, nil
}

func isBuiltinImportHeaderID(raw string) bool {
	if raw == importColTitle || raw == importColParent || raw == importColAssignees ||
		raw == importColSchedule || raw == importColError ||
		raw == importColID || raw == importColType || raw == importColStatus {
		return true
	}
	return strings.HasPrefix(raw, importRelationPrefix) ||
		strings.HasPrefix(raw, importRelationReversePrefix) ||
		strings.HasPrefix(raw, importCrossSpacePrefix)
}

func evaluateImportTargetColumn(col *RecordImportColumn, target recordImportTarget) {
	col.Target = target.ID
	if target.Hidden {
		col.TargetName = ""
		col.TargetKind = ""
	} else {
		col.TargetName = target.Name
		col.TargetKind = target.FieldKind
	}
	if target.Category == "annotation" {
		col.Target = ""
		col.Ignored = true
		col.Status = "ignored"
		col.ErrorCode = ""
		col.ErrorMessage = ""
		return
	}
	if target.ForbiddenReason != "" {
		col.Status = "error"
		col.ErrorCode = "field_write_forbidden"
		col.ErrorMessage = target.ForbiddenReason
		return
	}
	if !target.Writable {
		col.Status = "error"
		col.ErrorCode = "read_only_field"
		col.ErrorMessage = target.ReadOnlyReason
		if col.ErrorMessage == "" {
			col.ErrorMessage = "该字段为只读字段，不能导入"
		}
		return
	}
	col.Status = "matched"
	col.ErrorCode = ""
	col.ErrorMessage = ""
}

func matchRecordImportHeaders(schema recordImportSchemaContext, row1, row2 []string) (string, int, []RecordImportColumn) {
	var builtinIDs, idOnlyMatches, idMatches, nameMatches int
	for _, raw := range row1 {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if isBuiltinImportHeaderID(trimmed) {
			builtinIDs++
		}
		_, isID := schema.byID[trimmed]
		_, isName := schema.byName[trimmed]
		if isID {
			idMatches++
			if !isName {
				idOnlyMatches++
			}
		}
		if isName {
			nameMatches++
		}
	}
	headerMode := "name"
	if builtinIDs > 0 || (idMatches > 0 && (idOnlyMatches > 0 || idMatches > nameMatches)) {
		headerMode = "id"
	}

	columns := make([]RecordImportColumn, len(row1))
	for i, raw := range row1 {
		trimmed := strings.TrimSpace(raw)
		col := RecordImportColumn{Index: i, RawHeader: trimmed}
		if trimmed == "" {
			col.Status = "error"
			col.ErrorCode = "empty_column_header"
			col.ErrorMessage = "表头列名为空"
			columns[i] = col
			continue
		}
		if headerMode == "id" {
			target, exists := schema.byID[trimmed]
			if !exists {
				col.Status = "error"
				col.ErrorCode = "unknown_column"
				col.ErrorMessage = "找不到字段 ID「" + trimmed + "」"
			} else {
				evaluateImportTargetColumn(&col, target)
			}
		} else {
			matches := schema.byName[trimmed]
			switch len(matches) {
			case 0:
				col.Status = "error"
				col.ErrorCode = "unknown_column"
				col.ErrorMessage = "找不到字段名称「" + trimmed + "」"
			case 1:
				evaluateImportTargetColumn(&col, matches[0])
			default:
				col.Status = "error"
				col.ErrorCode = "ambiguous_column_name"
				col.ErrorMessage = "字段名称「" + trimmed + "」存在多个同名字段，请改用字段 ID 或手动指定映射"
			}
		}
		columns[i] = col
	}

	markDuplicateRecordImportTargets(columns)

	headerRows := 1
	if headerMode == "id" && len(row2) > 0 && isDisplayNameHeaderRow(schema, columns, row2) {
		headerRows = 2
		for i := range columns {
			if i < len(row2) {
				columns[i].LabelHeader = strings.TrimSpace(row2[i])
			}
			applyImportColumnLabelWarning(&columns[i], schema, true)
		}
	}
	return headerMode, headerRows, columns
}

func markDuplicateRecordImportTargets(columns []RecordImportColumn) {
	seenTarget := make(map[string]int, len(columns))
	for i := range columns {
		if columns[i].Ignored || columns[i].Target == "" {
			continue
		}
		if first, dup := seenTarget[columns[i].Target]; dup {
			columns[first].Status = "error"
			columns[first].WarningCode = ""
			columns[first].WarningMessage = ""
			columns[first].ErrorCode = "duplicate_column_mapping"
			columns[first].ErrorMessage = "多个列映射到同一字段「" + columns[first].Target + "」"
			columns[i].Status = "error"
			columns[i].WarningCode = ""
			columns[i].WarningMessage = ""
			columns[i].ErrorCode = "duplicate_column_mapping"
			columns[i].ErrorMessage = "多个列映射到同一字段「" + columns[i].Target + "」"
		} else {
			seenTarget[columns[i].Target] = i
		}
	}
}

func evaluateRecordImportColumnMappings(schema recordImportSchemaContext, columns []RecordImportColumn) []RecordImportColumn {
	result := slices.Clone(columns)
	for i := range result {
		col := &result[i]
		col.WarningCode = ""
		col.WarningMessage = ""
		if col.Ignored {
			col.Target = ""
			col.TargetName = ""
			col.TargetKind = ""
			col.Status = "ignored"
			col.ErrorCode = ""
			col.ErrorMessage = ""
			continue
		}
		targetID := strings.TrimSpace(col.Target)
		col.Target = targetID
		if targetID == "" {
			col.TargetName = ""
			col.TargetKind = ""
			col.Status = "error"
			if col.RawHeader == "" {
				col.ErrorCode = "empty_column_header"
				col.ErrorMessage = "表头列名为空"
			} else if col.ErrorCode != "ambiguous_column_name" && col.ErrorCode != "unknown_column" {
				col.ErrorCode = "unmapped_column"
				col.ErrorMessage = "该列尚未映射到有效字段"
			}
			continue
		}
		target, exists := schema.byID[targetID]
		if !exists {
			col.TargetName = ""
			col.TargetKind = ""
			col.Status = "error"
			col.ErrorCode = "unknown_column"
			col.ErrorMessage = "找不到字段 ID「" + targetID + "」"
			continue
		}
		evaluateImportTargetColumn(col, target)
	}
	markDuplicateRecordImportTargets(result)
	hasLabelRow := slices.ContainsFunc(result, func(c RecordImportColumn) bool { return c.LabelHeader != "" })
	for i := range result {
		applyImportColumnLabelWarning(&result[i], schema, hasLabelRow)
	}
	return result
}

func normalizeImportHeaderLabel(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(raw), " "))
}

func applyImportColumnLabelWarning(col *RecordImportColumn, schema recordImportSchemaContext, hasLabelRow bool) {
	col.WarningCode = ""
	col.WarningMessage = ""
	if !hasLabelRow || col.Status != "matched" || col.Target == "" || col.RawHeader != col.Target {
		return
	}
	target, exists := schema.byID[col.Target]
	if !exists || target.Hidden || target.Name == "" {
		return
	}
	if normalizeImportHeaderLabel(col.LabelHeader) != normalizeImportHeaderLabel(target.Name) {
		col.WarningCode = "label_header_mismatch"
		col.WarningMessage = "模板中的名称与当前字段名称不一致，已按字段 ID 匹配"
	}
}

func isDisplayNameHeaderRow(schema recordImportSchemaContext, columns []RecordImportColumn, row2 []string) bool {
	knownCount := 0
	matchedCount := 0
	for i, col := range columns {
		target, exists := schema.byID[col.RawHeader]
		if !exists || target.Hidden {
			continue
		}
		knownCount++
		var cell string
		if i < len(row2) {
			cell = row2[i]
		}
		normalizedCell := normalizeImportHeaderLabel(cell)
		if normalizedCell != "" && normalizedCell == normalizeImportHeaderLabel(target.Name) {
			matchedCount++
		}
	}
	return matchedCount > 0 && matchedCount*2 >= knownCount
}

func formatImportableExportCell(row recordQueryRow, meta recordExportMetadata, field Field, hasField bool, column string, forCSV bool) string {
	safe := func(text string) string {
		if forCSV {
			return safeRecordCSVText(text)
		}
		return text
	}
	switch column {
	case importColID:
		return safe(row.ID)
	case importColTitle:
		return safe(row.Title)
	case importColType:
		return safe(row.TypeID)
	case importColStatus:
		return safe(row.Status)
	case importColParent:
		return safe(meta.parentID)
	case importColAssignees:
		return safe(strings.Join(row.AssigneeIDs, "|"))
	case importColSchedule:
		return formatImportableSchedule(meta.scheduleStruct)
	default:
		if strings.HasPrefix(column, importRelationPrefix) || strings.HasPrefix(column, importRelationReversePrefix) {
			return safe(strings.Join(meta.relations[column], "|"))
		}
		raw := row.Values[column]
		if len(raw) == 0 || string(raw) == "null" {
			return ""
		}
		if hasField {
			switch field.Kind {
			case "multi_select", "multi_member", "tags":
				var items []string
				if json.Unmarshal(raw, &items) == nil {
					return safe(strings.Join(items, "|"))
				}
			case "date_range":
				var dr fieldDateRange
				if json.Unmarshal(raw, &dr) == nil && dr.StartDate != "" && dr.EndDate != "" {
					return dr.StartDate + " ~ " + dr.EndDate
				}
			case "boolean":
				var b bool
				if json.Unmarshal(raw, &b) == nil {
					if b {
						return "true"
					}
					return "false"
				}
			case "text", "rich_text", "url", "date", "select", "member":
				var text string
				if json.Unmarshal(raw, &text) == nil {
					return safe(text)
				}
			case "number", "percentage":
				return string(raw)
			}
		}
		if raw[0] == '"' {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				return safe(text)
			}
		}
		return string(raw)
	}
}

func formatImportableSchedule(schedule *Schedule) string {
	if schedule == nil || (schedule.StartDate == "" && schedule.DueDate == "") {
		return ""
	}
	if schedule.StartDate != "" && schedule.DueDate != "" {
		return schedule.StartDate + " ~ " + schedule.DueDate
	}
	if schedule.StartDate != "" {
		return schedule.StartDate + " ~"
	}
	return "~ " + schedule.DueDate
}
