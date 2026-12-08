package store

import (
	platformid "ones.local/backend/internal/platform/id"
)

func newSystemID() (string, error) {
	return platformid.NewString()
}

// ValidWorkItemID accepts the canonical form stored and exposed for work items.
func ValidWorkItemID(value string) bool {
	return validSystemID(value)
}

func validSystemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}
