package model

import (
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

const MaxCreateFieldValues = 40

func NormalizeFieldValues(projectID string, input map[string][]CrossSpaceFieldValue) (map[string][]CrossSpaceFieldValue, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCreateFieldValues {
		return nil, InvalidFieldValues()
	}
	result := make(map[string][]CrossSpaceFieldValue, len(input))
	count := 0
	for fieldID, values := range input {
		count += len(values)
		if !ValidIdentifier(fieldID) || values == nil || count > MaxCreateFieldValues {
			return nil, InvalidFieldValues()
		}
		if len(values) == 0 {
			continue
		}
		values = slices.Clone(values)
		slices.SortFunc(values, func(a, b CrossSpaceFieldValue) int {
			if comparison := strings.Compare(a.ProjectID, b.ProjectID); comparison != 0 {
				return comparison
			}
			return strings.Compare(a.RecordID, b.RecordID)
		})
		for i, value := range values {
			if !ValidIdentifier(value.ProjectID) || !platformid.IsValidUUIDv7(value.RecordID) ||
				value.ProjectID == projectID || (i > 0 && value == values[i-1]) {
				return nil, InvalidFieldValues()
			}
		}
		result[fieldID] = values
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

func InvalidFieldValues() error {
	return errs.Invalid("invalid_cross_space_field_values", "跨空间关联字段最多接受 40 个有效且不重复的目标工作项")
}

func FieldRelationIDs(bindings []ProjectCrossSpaceFieldBinding, typeID string) map[string]string {
	result := make(map[string]string)
	for _, binding := range bindings {
		if binding.TypeID == typeID {
			result[binding.FieldID] = binding.RelationID
		}
	}
	return result
}
