package store

import (
	"context"
	"encoding/json"
	"strings"
)

// The work item exporter emits spreadsheets that can be uploaded to import.
// These labels and access helpers belong to that export projection.
const (
	RecordImportFormatCSV       = "csv"
	RecordImportFormatXLSX      = "xlsx"
	RecordImportContentTypeCSV  = "text/csv; charset=utf-8"
	RecordImportContentTypeXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	recordImportSheetName       = "工作项导入"

	importColTitle              = "__title"
	importColParent             = "__parent"
	importColAssignees          = "__assignees"
	importColSchedule           = "__schedule"
	importColID                 = "__id"
	importColType               = "__type"
	importColStatus             = "__status"
	importRelationPrefix        = "__relation."
	importRelationReversePrefix = "__relation_reverse."
	importCrossSpacePrefix      = "__cross_space."
)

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
