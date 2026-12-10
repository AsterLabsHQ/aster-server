package store

import "ones.local/backend/internal/definitionkit/configengine"

// ValidateDefinitionForTest normalizes and validates a definition the way publishing a project
// definition draft does before it reads the database.
func ValidateDefinitionForTest(definition *ProjectDefinition) error {
	if err := configengine.NormalizeProjectDefinition(definition); err != nil {
		return err
	}
	return configengine.ValidateProjectPublication(*definition)
}

// NormalizeDefinitionForTest normalizes a definition the way saving a definition draft does.
func NormalizeDefinitionForTest(definition *ProjectDefinition) error {
	return configengine.NormalizeProjectDefinition(definition)
}
