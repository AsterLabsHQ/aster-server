package workitem

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	attachmentFieldKind = "attachment"
	compoundFieldKind   = "compound"
	formulaFieldKind    = "formula"
	maxRichTextBytes    = 32 * 1024
)

func invalidRecordFilter(message string) error { return invalid("invalid_record_filter", message) }

func crossSpaceRelatedFilterOperand(filter crossspacemodel.CrossSpaceRelatedViewFilter) (string, string, error) {
	field := configengine.RecordFilterField{Kind: filter.FieldKind}
	input := RecordQueryFilter{Operator: filter.Operator, Value: filter.Value}
	if (field.Kind != "select" && field.Kind != "multi_select") || filter.Operator == "is_empty" || filter.Operator == "is_set" {
		return configengine.RecordFilterOperand(input, field)
	}
	const optionLabelMax = 120
	if field.Kind == "select" && (filter.Operator == "eq" || filter.Operator == "ne") {
		var label string
		if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
			return "string", string(filter.Value), nil
		}
	}
	if field.Kind == "multi_select" {
		switch filter.Operator {
		case "eq", "ne":
			var labels []string
			if json.Unmarshal(filter.Value, &labels) == nil && labels != nil && !slices.ContainsFunc(labels, func(label string) bool {
				return !configText(label, optionLabelMax) || strings.TrimSpace(label) != label
			}) {
				return "array", string(filter.Value), nil
			}
		case "contains":
			var label string
			if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
				return "array", label, nil
			}
		}
	}
	return "", "", invalidRecordFilter("跨空间单选须比较选项名称，多选须比较选项名称列表或检查是否包含一个名称")
}

func recordValueCleared(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

func parseTagList(raw json.RawMessage) ([]string, error) { return workitemmodel.ParseTagList(raw) }

func choiceFieldOptions(field configmodel.Field, value json.RawMessage) []string {
	return workitemmodel.ChoiceFieldOptions(field, value)
}

func parseFieldIDList(raw json.RawMessage) ([]string, error) {
	return workitemmodel.ParseFieldIDList(raw)
}

type fieldDateRange = validate.FieldDateRange

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

func panoramaDisplayValue(field configmodel.Field, value json.RawMessage) (string, bool) {
	if (field.Kind == "number" || field.Kind == "percentage") && len(value) > 0 &&
		(value[0] == '-' || (value[0] >= '0' && value[0] <= '9')) {
		return string(value), true
	}
	return panoramaOptionLabel(field, value)
}

func panoramaOptionLabel(field configmodel.Field, value json.RawMessage) (string, bool) {
	var ids []string
	switch field.Kind {
	case "select":
		var id string
		if err := json.Unmarshal(value, &id); err != nil || id == "" {
			return "", false
		}
		ids = []string{id}
	case "multi_select":
		if err := json.Unmarshal(value, &ids); err != nil || len(ids) == 0 {
			return "", false
		}
	default:
		return "", false
	}
	options := indexBy(field.Options, func(option configmodel.Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return "", false
		}
		labels = append(labels, option.Label)
	}
	return strings.Join(labels, "、"), true
}

type recordQueryPosition struct {
	Version                       int        `json:"v"`
	Scope                         string     `json:"scope"`
	ConfigRevision                int64      `json:"configRevision"`
	ViewRevision                  string     `json:"viewRevision,omitempty"`
	BusinessLineDirectoryRevision *int64     `json:"businessLineDirectoryRevision,omitempty"`
	ID                            string     `json:"id"`
	At                            *time.Time `json:"at,omitempty"`
	Title                         *string    `json:"title,omitempty"`
}

func recordQueryRevisionFingerprint(scope string, configRevision int64, viewRevision string) string {
	raw := scope + ":" + strconv.FormatInt(configRevision, 10) + ":" + viewRevision
	return recordQueryChecksum([]byte(raw))
}

func (position recordQueryPosition) fingerprint(scope string) string {
	scope = recordQueryRevisionFingerprint(scope, position.ConfigRevision, position.ViewRevision)
	if position.BusinessLineDirectoryRevision != nil {
		scope = recordQueryChecksum([]byte(scope + ":" + strconv.FormatInt(*position.BusinessLineDirectoryRevision, 10)))
	}
	return scope
}

func encodeRecordCandidateCursor(scope string, configRevision int64, id string, createdAt time.Time) (string, error) {
	position := recordQueryPosition{
		Version: 1, ConfigRevision: configRevision, ID: id, At: &createdAt,
	}
	position.Scope = position.fingerprint(scope)
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordCandidateCursor(cursor, scope string, configRevision int64) (recordQueryPosition, error) {
	if cursor == "" {
		return recordQueryPosition{}, nil
	}
	badCursor := invalid("invalid_cursor", "工作项查询分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return recordQueryPosition{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return recordQueryPosition{}, badCursor
	}
	var position recordQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 ||
		!workitembiz.ValidWorkItemID(position.ID) || position.ConfigRevision < 0 || position.ViewRevision != "" ||
		position.BusinessLineDirectoryRevision != nil ||
		position.Scope != position.fingerprint(scope) ||
		position.At == nil || position.Title != nil || position.At.IsZero() {
		return recordQueryPosition{}, badCursor
	}
	if position.ConfigRevision != configRevision {
		return recordQueryPosition{}, conflict("stale_query_cursor", "项目配置或保存视图已更新，从查询首屏重新加载")
	}
	return position, nil
}
