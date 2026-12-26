package importexport

import (
	"context"
	"slices"
	"strings"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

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
	Options                 []importexportbiz.Option
	importablePaths         map[string]string
	Field                   *Field
	Relation                *Relation
	RelationDirection       string
	CrossSpaceField         *ProjectCrossSpaceFieldDefinition
	CrossSpaceRelationID    string
	CrossSpacePeerProjectID string
}

type recordImportSchemaContext struct {
	mode               string
	typeID             string
	kind               ProjectWorkItemType
	cellRules          CellRules
	targets            []recordImportTarget
	byID               map[string]recordImportTarget
	byName             map[string][]recordImportTarget
	hierarchyRelations []Relation
	date1904           bool
	current            *Record
	csv                bool
}

func (schema recordImportSchemaContext) isUpdate() bool {
	return schema.mode == importexportbiz.RecordImportModeUpdate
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
	// Header detection, explicit mappings and template output use the
	// same readable index. Unreadable targets behave as missing.
	if target.Hidden {
		return
	}
	if _, exists := schema.byID[target.ID]; exists {
		return
	}
	if schema.isUpdate() && len(target.Options) > 0 {
		if paths := importOptionPaths(target.Options); len(paths) > 0 {
			labels := make(map[string]string, len(target.Options))
			for _, opt := range target.Options {
				labels[opt.ID] = opt.Label
			}
			target.importablePaths = workitemquery.ImportableOptionPaths(labels, paths)
		}
	}
	schema.targets = append(schema.targets, target)
	schema.byID[target.ID] = target
	if target.Name != "" {
		schema.byName[target.Name] = append(schema.byName[target.Name], target)
	}
}

func normalizeRecordImportFormat(format string, defaultFormat string) (string, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		return defaultFormat, nil
	}
	if format != importexportbiz.RecordImportFormatCSV && format != importexportbiz.RecordImportFormatXLSX {
		return "", invalid("invalid_import_format", "文件格式仅支持 xlsx 或 csv")
	}
	return format, nil
}

func normalizeRecordImportMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return importexportbiz.RecordImportModeCreate, nil
	}
	if mode != importexportbiz.RecordImportModeCreate && mode != importexportbiz.RecordImportModeUpdate {
		return "", invalid("invalid_import_mode", "导入模式仅支持 create 或 update")
	}
	return mode, nil
}

func (s *Service) loadRecordImportSchemaContext(ctx context.Context, actor importexportbiz.Actor, access recordAccess, revision int64, mode, typeID string) (recordImportSchemaContext, error) {
	definition, err := access.Definition(ctx, revision, typeID)
	if err != nil {
		return recordImportSchemaContext{}, err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return recordImportSchemaContext{}, err
	}
	return s.buildRecordImportSchemaContext(ctx, actor, access, definition, kind, mode)
}

func (s *Service) buildRecordImportSchemaContext(ctx context.Context, actor importexportbiz.Actor, access recordAccess, definition ProjectDefinition, kind ProjectWorkItemType, mode string) (recordImportSchemaContext, error) {
	if mode == "" {
		mode = importexportbiz.RecordImportModeCreate
	}
	typeID := kind.ID
	schema := recordImportSchemaContext{
		mode:      mode,
		typeID:    typeID,
		kind:      kind,
		cellRules: s.collaborators.CellRules,
		byID:      make(map[string]recordImportTarget),
		byName:    make(map[string][]recordImportTarget),
	}
	isUpdate := schema.isUpdate()
	for _, rel := range definition.Relations {
		if rel.Hierarchy && rel.TargetTypeID == typeID {
			schema.hierarchyRelations = append(schema.hierarchyRelations, rel)
		}
	}
	// Existing custom fields keep their meaning even when hidden from the uploader.
	identifiers := []string{importexportbiz.ImportColID}
	if _, custom := kind.Fields[importexportbiz.ImportColCode]; !custom {
		identifiers = append(identifiers, importexportbiz.ImportColCode)
	}
	if isUpdate {
		for _, id := range identifiers {
			schema.addTarget(recordImportTarget{
				ID:        id,
				Name:      recordExportColumnTitles[id],
				Category:  "identifier",
				FieldKind: "identifier",
				Writable:  true,
			})
		}
	}
	schema.addTarget(recordImportTarget{
		ID: importexportbiz.ImportColTitle, Name: recordExportColumnTitles[importexportbiz.ImportColTitle], Category: "builtin",
		FieldKind: "text", Required: !isUpdate, Writable: true,
	})
	parentTarget := recordImportTarget{
		ID: importexportbiz.ImportColParent, Name: recordExportColumnTitles[importexportbiz.ImportColParent], Category: "builtin",
		FieldKind: "parent", Writable: !isUpdate && (kind.IsTask || len(schema.hierarchyRelations) > 0),
	}
	if isUpdate {
		parentTarget.ReadOnlyReason = "更新导入不支持修改父工作项"
	} else if !parentTarget.Writable {
		parentTarget.ReadOnlyReason = "当前工作项类型未配置父子层级关系，无法导入父工作项列"
	}
	schema.addTarget(parentTarget)

	assigneesTarget := recordImportTarget{
		ID: importexportbiz.ImportColAssignees, Name: recordExportColumnTitles[importexportbiz.ImportColAssignees], Category: "builtin",
		FieldKind: "multi_member", Writable: !actor.IsApplication(),
	}
	if !assigneesTarget.Writable {
		if isUpdate {
			assigneesTarget.ForbiddenReason = "应用身份在更新工作项时无权修改执行成员"
		} else {
			assigneesTarget.ForbiddenReason = "应用身份在创建工作项时无权指派执行成员"
		}
	}
	schema.addTarget(assigneesTarget)

	schema.addTarget(recordImportTarget{
		ID: importexportbiz.ImportColSchedule, Name: recordExportColumnTitles[importexportbiz.ImportColSchedule], Category: "builtin",
		FieldKind: "schedule", Writable: true,
	})

	fields := kind.Fields
	orderedIDs := make([]string, 0, len(kind.FieldBindings))
	seenField := make(map[string]bool, len(kind.FieldBindings))
	formRequired := make(map[string]bool)
	for _, item := range kind.FormFields {
		if _, ok := fields[item.FieldID]; ok && !seenField[item.FieldID] {
			orderedIDs = append(orderedIDs, item.FieldID)
			seenField[item.FieldID] = true
		}
		if item.Required {
			formRequired[item.FieldID] = true
		}
	}
	for _, binding := range kind.FieldBindings {
		if !seenField[binding.FieldID] {
			orderedIDs = append(orderedIDs, binding.FieldID)
			seenField[binding.FieldID] = true
		}
	}
	for _, fieldID := range orderedIDs {
		field := fields[fieldID]
		canRead, err := access.AllowsField(ctx, typeID, field, false)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		if !canRead {
			continue
		}
		fieldCopy := field
		target := recordImportTarget{
			ID:        field.ID,
			Name:      field.Name,
			Category:  "field",
			FieldKind: field.Kind,
			Required:  !isUpdate && (field.Required || formRequired[field.ID]),
			Options:   slices.Clone(field.Options),
			Field:     &fieldCopy,
		}
		switch field.Kind {
		case formulaFieldKind:
			target.ReadOnlyReason = "公式字段为自动计算只读字段，不能导入"
		case attachmentFieldKind:
			target.ReadOnlyReason = "附件字段暂不支持通过批量导入写入"
		default:
			canWrite, err := access.AllowsField(ctx, typeID, field, true)
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			// A member may hold a field's write role on specific items; ordinary update enforces it per row.
			if !canWrite && isUpdate && !actor.IsApplication() && len(field.WriteRoleIDs) > 0 {
				canWrite = true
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
		canReadFilter, err := access.CanReadFilterField(ctx, rel)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		if rel.SourceTypeID == typeID {
			relCopy := rel
			peerReadable, err := access.CanReadPeerType(ctx, typesByID[rel.TargetTypeID])
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			target := recordImportTarget{
				ID:                importexportbiz.ImportRelationPrefix + rel.ID,
				Name:              rel.Name,
				Category:          "relation",
				FieldKind:         "relation",
				Writable:          !isUpdate && canReadFilter && peerReadable,
				Hidden:            !canReadFilter || !peerReadable,
				Relation:          &relCopy,
				RelationDirection: "forward",
			}
			if isUpdate {
				target.ReadOnlyReason = "更新导入不支持修改关联关系"
			}
			schema.addTarget(target)
		}
		if rel.TargetTypeID == typeID {
			relCopy := rel
			peerReadable, err := access.CanReadPeerType(ctx, typesByID[rel.SourceTypeID])
			if err != nil {
				return recordImportSchemaContext{}, err
			}
			target := recordImportTarget{
				ID:                importexportbiz.ImportRelationReversePrefix + rel.ID,
				Name:              rel.ReverseName,
				Category:          "relation",
				FieldKind:         "relation",
				Writable:          !isUpdate && canReadFilter && peerReadable,
				Hidden:            !canReadFilter || !peerReadable,
				Relation:          &relCopy,
				RelationDirection: "reverse",
			}
			if isUpdate {
				target.ReadOnlyReason = "更新导入不支持修改关联关系"
			}
			schema.addTarget(target)
		}
	}

	if len(kind.CrossSpaceFields) > 0 {
		peers, err := access.CrossSpacePeers(ctx, typeID)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		for i := range kind.CrossSpaceFields {
			csField := kind.CrossSpaceFields[i]
			if !slices.Contains(csField.Contexts, crossSpaceFieldCreate) {
				continue
			}
			csCopy := csField
			peer := peers[csField.ID]
			relID, peerProjectID := peer.RelationID, peer.ProjectID
			target := recordImportTarget{
				ID:                      importexportbiz.ImportCrossSpacePrefix + csField.ID,
				Name:                    csField.Name,
				Category:                "cross_space_field",
				FieldKind:               "cross_space_relation",
				Required:                !isUpdate && csField.RequiredOnCreate,
				CrossSpaceField:         &csCopy,
				CrossSpaceRelationID:    relID,
				CrossSpacePeerProjectID: peerProjectID,
			}
			if isUpdate {
				target.ReadOnlyReason = "更新导入不支持修改跨空间关联字段"
			} else if relID != "" && peerProjectID != "" {
				target.Writable = true
			} else {
				target.ReadOnlyReason = "跨空间关联字段尚未绑定有效关系，无法导入"
			}
			schema.addTarget(target)
		}
	}

	if !isUpdate {
		for _, id := range identifiers {
			schema.addTarget(recordImportTarget{
				ID:             id,
				Name:           recordExportColumnTitles[id],
				Category:       "readonly_builtin",
				FieldKind:      "readonly",
				Writable:       false,
				ReadOnlyReason: "系统只读列不能导入",
			})
		}
	}
	for _, id := range []string{importexportbiz.ImportColType, importexportbiz.ImportColStatus} {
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
		ID:        importexportbiz.ImportColError,
		Name:      "错误说明",
		Category:  "annotation",
		FieldKind: "annotation",
		Writable:  false,
	})
	return schema, nil
}

var recordExportColumnTitles = map[string]string{
	"__id": "工作项 ID", "__code": "展示编号", "__title": "名称", "__type": "工作项类型 ID", "__status": "状态 ID",
	"__parent": "父工作项", "__assignees": "执行成员 ID", "__schedule": "排期",
}

func isBuiltinImportHeaderID(raw string) bool {
	if raw == importexportbiz.ImportColTitle || raw == importexportbiz.ImportColParent || raw == importexportbiz.ImportColAssignees ||
		raw == importexportbiz.ImportColSchedule || raw == importexportbiz.ImportColError ||
		raw == importexportbiz.ImportColID || raw == importexportbiz.ImportColCode || raw == importexportbiz.ImportColType || raw == importexportbiz.ImportColStatus {
		return true
	}
	return strings.HasPrefix(raw, importexportbiz.ImportRelationPrefix) ||
		strings.HasPrefix(raw, importexportbiz.ImportRelationReversePrefix) ||
		strings.HasPrefix(raw, importexportbiz.ImportCrossSpacePrefix)
}

func evaluateImportTargetColumn(col *importexportbiz.RecordImportColumn, target recordImportTarget) {
	col.Target = target.ID
	col.TargetName = target.Name
	col.TargetKind = target.FieldKind
	if target.Category == "annotation" {
		col.Target = ""
		col.TargetName = ""
		col.TargetKind = ""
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

func matchRecordImportHeaders(schema recordImportSchemaContext, row1, row2 []string) (string, int, []importexportbiz.RecordImportColumn) {
	var builtinIDs, idOnlyMatches, idMatches, nameMatches int
	for _, raw := range row1 {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if isBuiltinImportHeaderID(trimmed) && (trimmed != importexportbiz.ImportColCode || schema.byID[trimmed].Category != "field") {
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

	columns := make([]importexportbiz.RecordImportColumn, len(row1))
	for i, raw := range row1 {
		trimmed := strings.TrimSpace(raw)
		col := importexportbiz.RecordImportColumn{Index: i, RawHeader: trimmed}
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
	if schema.isUpdate() && schema.byID[importexportbiz.ImportColCode].Category == "identifier" {
		// When an exported file carries both __id and __code, prefer __id and auto-ignore __code.
		hasID := slices.ContainsFunc(columns, func(c importexportbiz.RecordImportColumn) bool {
			return !c.Ignored && c.Status == "matched" && c.Target == importexportbiz.ImportColID
		})
		if hasID {
			for i := range columns {
				if !columns[i].Ignored && columns[i].Status == "matched" && columns[i].Target == importexportbiz.ImportColCode {
					columns[i].Target = ""
					columns[i].TargetName = ""
					columns[i].TargetKind = ""
					columns[i].Ignored = true
					columns[i].Status = "ignored"
					columns[i].ErrorCode = ""
					columns[i].ErrorMessage = ""
				}
			}
		}
	}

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

func markDuplicateRecordImportTargets(columns []importexportbiz.RecordImportColumn) {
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

func evaluateRecordImportColumnMappings(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn) []importexportbiz.RecordImportColumn {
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
	if schema.isUpdate() && schema.byID[importexportbiz.ImportColCode].Category == "identifier" {
		hasID := slices.ContainsFunc(result, func(c importexportbiz.RecordImportColumn) bool {
			return !c.Ignored && c.Status == "matched" && c.Target == importexportbiz.ImportColID
		})
		if hasID {
			for i := range result {
				if !result[i].Ignored && result[i].Status == "matched" && result[i].Target == importexportbiz.ImportColCode {
					result[i].Status = "error"
					result[i].WarningCode = ""
					result[i].WarningMessage = ""
					result[i].ErrorCode = "conflicting_identifier_mapping"
					result[i].ErrorMessage = "已映射工作项 ID 列，不能同时映射展示编号列，请忽略展示编号列"
				}
			}
		}
	}
	hasLabelRow := slices.ContainsFunc(result, func(c importexportbiz.RecordImportColumn) bool { return c.LabelHeader != "" })
	for i := range result {
		applyImportColumnLabelWarning(&result[i], schema, hasLabelRow)
	}
	return result
}

func findUpdateIdentifierColumn(columns []importexportbiz.RecordImportColumn) (importexportbiz.RecordImportColumn, bool) {
	for _, col := range columns {
		if !col.Ignored && col.Status == "matched" && col.TargetKind == "identifier" {
			return col, true
		}
	}
	return importexportbiz.RecordImportColumn{}, false
}

func recordImportMappingErrors(mode string, columns []importexportbiz.RecordImportColumn) []importexportbiz.RecordImportColumn {
	errs := recordImportColumnErrors(columns)
	if mode != importexportbiz.RecordImportModeUpdate {
		return errs
	}
	hasAnyIdentifier := slices.ContainsFunc(columns, func(col importexportbiz.RecordImportColumn) bool {
		return !col.Ignored && col.TargetKind == "identifier"
	})
	if !hasAnyIdentifier {
		errs = append(errs, importexportbiz.RecordImportColumn{
			Index:        0,
			RawHeader:    "",
			Target:       importexportbiz.ImportColID,
			TargetName:   recordExportColumnTitles[importexportbiz.ImportColID],
			TargetKind:   "identifier",
			Status:       "error",
			ErrorCode:    "missing_identifier_column",
			ErrorMessage: "更新模式必须映射工作项 ID（__id）或展示编号（__code）列。若 __code 是自定义字段，请使用 __id",
		})
	}
	return errs
}

func normalizeImportHeaderLabel(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(raw), " "))
}

func applyImportColumnLabelWarning(col *importexportbiz.RecordImportColumn, schema recordImportSchemaContext, hasLabelRow bool) {
	col.WarningCode = ""
	col.WarningMessage = ""
	if !hasLabelRow || col.Status != "matched" || col.Target == "" || col.RawHeader != col.Target {
		return
	}
	target, exists := schema.byID[col.Target]
	if !exists || target.Name == "" {
		return
	}
	if normalizeImportHeaderLabel(col.LabelHeader) != normalizeImportHeaderLabel(target.Name) {
		col.WarningCode = "label_header_mismatch"
		col.WarningMessage = "模板中的名称与当前字段名称不一致，已按字段 ID 匹配"
	}
}

func isDisplayNameHeaderRow(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, row2 []string) bool {
	knownCount := 0
	matchedCount := 0
	for i, col := range columns {
		target, exists := schema.byID[col.RawHeader]
		if !exists {
			continue
		}
		knownCount++
		var cell string
		if i < len(row2) {
			cell = row2[i]
		}
		if schema.isUpdate() && target.Category == "identifier" {
			// A title can equal its display label on a real data row.
			if _, err := parseUpdateIdentifier(importexportbiz.RecordImportColumn{Target: target.ID, Index: i}, row2); err == nil {
				return false
			}
		}
		normalizedCell := normalizeImportHeaderLabel(cell)
		if normalizedCell != "" && normalizedCell == normalizeImportHeaderLabel(target.Name) {
			matchedCount++
		}
	}
	return matchedCount > 0 && matchedCount*2 >= knownCount
}
