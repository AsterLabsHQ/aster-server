package crossspacecontract

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/platform/errs"
)

func IsSyncFieldKind(kind string) bool {
	switch kind {
	case "text", "number", "date", "boolean", "url", "percentage", "select", "multi_select":
		return true
	default:
		return false
	}
}

func MapCrossSpaceSyncValue(source, target SyncFieldValue, value json.RawMessage, options map[string]string) (json.RawMessage, string) {
	if source.Kind != target.Kind || !IsSyncFieldKind(source.Kind) {
		return nil, "field_unavailable"
	}
	if value == nil {
		// The worker proves these source IDs against a committed field change and
		// its latest value. An absent attribute here represents an explicit clear.
		value = json.RawMessage("null")
	}
	if err := source.ValidateValue(value); err != nil {
		return nil, "source_value_unavailable"
	}
	if !bytes.Equal(bytes.TrimSpace(value), []byte("null")) && (source.Kind == "select" || source.Kind == "multi_select") {
		var ids []string
		if source.Kind == "select" {
			var id string
			_ = json.Unmarshal(value, &id)
			ids = []string{id}
		} else {
			_ = json.Unmarshal(value, &ids)
		}
		mapped := make([]string, 0, len(ids))
		for _, id := range ids {
			option, exists := options[id]
			if !exists {
				return nil, "option_not_mapped"
			}
			if !slices.Contains(mapped, option) {
				mapped = append(mapped, option)
			}
		}
		if source.Kind == "select" {
			value, _ = json.Marshal(mapped[0])
		} else {
			value, _ = json.Marshal(mapped)
		}
	}
	if err := target.ValidateValue(value); err != nil {
		return nil, "target_value_unavailable"
	}
	return value, ""
}

func SyncDomainStatus(err error) int {
	var domain *errs.Error
	if errors.As(err, &domain) {
		return domain.Status
	}
	return 0
}
