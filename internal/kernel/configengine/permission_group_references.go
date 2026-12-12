package configengine

import "slices"

// SpaceGroupLookup resolves which permission group IDs from ids exist in the tenant/space scope.
type SpaceGroupLookup func(ids []string) (map[string]bool, error)

// ValidateSpacePermissionGroupReferences checks all action-policy and read/write group references using lookup.
func ValidateSpacePermissionGroupReferences(configuration ProjectDefinition, lookup SpaceGroupLookup) error {
	var actionIDs []string
	VisitSpaceActionPolicyGroups(configuration, func(_ ProjectWorkItemType, ids []string) {
		actionIDs = append(actionIDs, ids...)
	})
	if len(actionIDs) > 0 {
		existing, err := lookup(actionIDs)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(actionIDs, func(id string) bool { return !existing[id] }) {
			return InvalidSpaceActionPolicyGroupReferences()
		}
	}
	var rwIDs []string
	VisitSpaceReadWriteGroupReferences(configuration, func(_ ProjectWorkItemType, _, _ string, ids []string) {
		rwIDs = append(rwIDs, ids...)
	})
	if len(rwIDs) > 0 {
		existing, err := lookup(rwIDs)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(rwIDs, func(id string) bool { return !existing[id] }) {
			return InvalidSpaceReadWriteGroupReferences()
		}
	}
	return nil
}
