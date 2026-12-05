package store

import (
	"github.com/google/uuid"

	platformid "ones.local/backend/internal/platform/id"
)

func newSystemID() (string, error) {
	return platformid.NewString()
}

func newSystemUUID() (uuid.UUID, error) {
	return platformid.NewUUIDv7()
}

// ValidWorkItemID accepts the canonical form stored and exposed for work items.
func ValidWorkItemID(value string) bool {
	return validSystemID(value)
}

func validSystemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}

func validRecordIDs(values []string, limit int) bool {
	if len(values) > limit {
		return false
	}
	seen := make(map[string]bool, len(values))
	for _, id := range values {
		if !ValidWorkItemID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
