package workitem

import (
	"encoding/json"
	"strings"
)

// NormalizeCrossSpaceCandidateDraftValues validates the draft values used by candidate policies.
func NormalizeCrossSpaceCandidateDraftValues(values map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(values) > 200 {
		return nil, false
	}
	normalized := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		var draft any
		if !ConfigIdentifier.MatchString(id) || !ValidFieldJSON(value) || json.Unmarshal(value, &draft) != nil {
			return nil, false
		}
		switch draft := draft.(type) {
		case nil:
		case string:
			if strings.ContainsRune(draft, 0) {
				return nil, false
			}
		case []any:
			for _, item := range draft {
				name, ok := item.(string)
				if !ok || strings.ContainsRune(name, 0) {
					return nil, false
				}
			}
		default:
			return nil, false
		}
		canonical, err := json.Marshal(draft)
		if err != nil {
			return nil, false
		}
		normalized[id] = canonical
	}
	return normalized, true
}
