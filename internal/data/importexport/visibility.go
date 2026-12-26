package importexport

import (
	"context"
	"errors"
	"slices"
	"strings"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

type recordImportOutputVisibility struct {
	admin   bool
	update  bool
	targets map[string]recordImportTarget
}

// Project a historical session using the current catalog. Ownership of the
// upload permits seeing its cells and header text, not its old catalog grants.
func (s *Service) projectRecordImportSession(ctx context.Context, actor importexportbiz.Actor, access recordAccess, revision int64, session importexportbiz.RecordImportSession) (importexportbiz.RecordImportSession, recordImportOutputVisibility, error) {
	visibility := recordImportOutputVisibility{admin: access.Admin, update: session.Mode == importexportbiz.RecordImportModeUpdate}
	if actor.IsApplication() && visibility.update {
		if err := access.CheckReadScope(ctx); err != nil {
			return importexportbiz.RecordImportSession{}, visibility, err
		}
	}
	var schema recordImportSchemaContext
	if revision > 0 {
		definition, err := access.Definition(ctx, revision, session.TypeID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, visibility, err
		}
		kind, err := configuredProjectType(definition, session.TypeID)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "unknown_type" {
				return importexportbiz.RecordImportSession{}, visibility, err
			}
		} else {
			readable, err := access.CanReadPeerType(ctx, kind)
			if err != nil {
				return importexportbiz.RecordImportSession{}, visibility, err
			}
			if readable {
				schema, err = s.buildRecordImportSchemaContext(ctx, actor, access, definition, kind, session.Mode)
				if err != nil {
					return importexportbiz.RecordImportSession{}, visibility, err
				}
			}
		}
	}
	visibility.targets = schema.byID
	source, err := resolveRecordImportSource(session.SourceFormat)
	if err != nil {
		return importexportbiz.RecordImportSession{}, visibility, err
	}
	columns := projectRecordImportColumns(source, schema, session.HeaderMode, session.Columns, nil)
	if session.PreviewConfigRevision == nil || *session.PreviewConfigRevision != revision || !slices.Equal(columns, session.Columns) {
		session.PreviewHash = ""
	}
	session.Columns = columns
	return session, visibility, nil
}

// Remove revoked target IDs before normal evaluation so an unavailable target
// cannot affect a visible duplicate warning or reveal its own previous label.
func projectRecordImportColumns(source recordImportSource, schema recordImportSchemaContext, headerMode string,
	columns []importexportbiz.RecordImportColumn, requestedTargets map[int]bool,
) []importexportbiz.RecordImportColumn {
	visible := slices.Clone(columns)
	for i := range visible {
		col := &visible[i]
		if _, allowed := schema.byID[col.Target]; col.Target == "" || allowed || requestedTargets[col.Index] {
			continue
		}
		*col = importexportbiz.RecordImportColumn{
			Index: col.Index, RawHeader: col.RawHeader, LabelHeader: col.LabelHeader, Ignored: col.Ignored,
		}
		if col.RawHeader != "" && !col.Ignored {
			col.ErrorCode = "unknown_column"
			if headerMode == "id" {
				col.ErrorMessage = "找不到字段 ID「" + col.RawHeader + "」"
			} else {
				col.ErrorMessage = "找不到字段名称「" + col.RawHeader + "」"
			}
		}
	}
	return source.EvaluateMappings(schema, visible)
}

func recordImportColumnErrors(columns []importexportbiz.RecordImportColumn) []importexportbiz.RecordImportColumn {
	errs := make([]importexportbiz.RecordImportColumn, 0)
	for _, col := range columns {
		if col.Status == "error" {
			errs = append(errs, col)
		}
	}
	return errs
}

const unavailableImportRowDescription = "此行未导入，部分错误详情当前不可用"

func (visibility recordImportOutputVisibility) formatImportErrorDescription(
	useExecutionErrors bool, previewErrors []importexportbiz.RecordImportRowError, column, message, code string,
) string {
	if visibility.admin {
		return formatImportErrorDescription(useExecutionErrors, previewErrors, column, message, code)
	}
	if len(previewErrors) == 0 || (useExecutionErrors && message != "") {
		text := visibility.safeImportErrorDescription(column, code)
		if text == "" {
			return unavailableImportRowDescription
		}
		return text
	}

	var result []string
	addUnavailable := false
	for _, item := range previewErrors {
		if text := visibility.safeImportErrorDescription(item.Column, item.Code); text != "" {
			result = append(result, text)
		} else {
			addUnavailable = true
		}
	}
	if addUnavailable {
		result = append(result, unavailableImportRowDescription)
	}
	return strings.Join(result, "; ")
}

// Historical error payloads contain arbitrary domain text and often have no
// resource identity. Render only known diagnostics whose column is still
// readable. A readable link definition does not prove its old peer is readable.
func (visibility recordImportOutputVisibility) safeImportErrorDescription(column, code string) string {
	if code == "import_canceled" {
		return "导入任务已取消"
	}
	if code == "import_row_changed" {
		return importRowChanged().Message
	}
	if visibility.update && code == "record_not_found" && visibility.targets[column].Category == "" {
		return invisibleRecord().Message
	}
	if code == "record_visibility_rule_forbidden" && column == "" {
		return "此操作会使工作项超出当前身份的可见范围"
	}
	target, readable := visibility.targets[column]
	if !readable || target.Category == "relation" || target.Category == "cross_space_field" || column == importexportbiz.ImportColParent {
		return ""
	}
	var message string
	switch code {
	case "missing_record_identifier":
		message = "缺少工作项标识"
	case "invalid_record_identifier":
		message = "工作项标识格式无效"
	case "record_not_found":
		message = "工作项不存在或无法访问"
	case "record_type_mismatch":
		message = "工作项类型与当前导入会话不一致"
	case "duplicate_import_record":
		message = "导入文件中存在多行指向同一工作项"
	case "record_frozen":
		message = "该工作项已冻结，请先解冻后再操作"
	case "record_terminated":
		message = "该工作项已终止，请先恢复后再操作"
	case "record_action_forbidden":
		message = "当前身份没有此工作项类型的操作权限"
	case "field_write_forbidden":
		message = "当前身份没有该字段的写权限"
	case "relation_filter_conflict":
		message = "字段修改会使已有的关联失效，请先调整关联"
	case "detail_form_required_field":
		message = "请保留或补齐详情表单的必填字段"
	case "form_field_hidden":
		message = "当前表单条件下该字段已隐藏，不能修改"
	case "form_field_read_only":
		message = "当前表单条件下该字段为只读，不能修改"
	case "record_visibility_rule_forbidden":
		message = "此操作会使工作项超出当前身份的可见范围"
	case "required_field":
		message = "必填字段「" + target.Name + "」不能为空"
	case "invalid_title":
		if column != importexportbiz.ImportColTitle {
			return ""
		}
		message = "标题应为 1 至 200 个字符"
	case "invalid_field_value", "invalid_field_option", "ambiguous_field_option", "field_option_disabled", "field_option_has_children", "duplicate_field_option", "invalid_member", "invalid_member_reference", "duplicate_member", "invalid_assignee":
		message = "填写的字段值无效"
	case "invalid_schedule", "invalid_schedule_date", "invalid_schedule_range", "invalid_estimate_minutes":
		message = "排期值无效"
	default:
		return ""
	}
	return "[" + column + "] " + message
}
