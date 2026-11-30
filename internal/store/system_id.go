package store

import (
	"fmt"

	"github.com/google/uuid"
)

func newSystemID() (string, error) {
	id, err := newSystemUUID()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func newSystemUUID() (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate system ID: %w", err)
	}
	return id, nil
}

// ValidWorkItemID accepts the canonical form stored and exposed for work items.
func ValidWorkItemID(value string) bool {
	return validSystemID(value)
}

func validSystemID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.Version() == 7 && id.Variant() == uuid.RFC4122 && id.String() == value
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
