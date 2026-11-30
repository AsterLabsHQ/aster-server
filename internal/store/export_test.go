package store

// ValidateDefinitionForTest normalizes and validates a definition the way publishing a project
// definition draft does before it reads the database.
func ValidateDefinitionForTest(definition *SpaceConfiguration) error {
	if err := normalizeSpaceConfiguration(definition); err != nil {
		return err
	}
	return validateSpacePublication(*definition)
}

// NormalizeDefinitionForTest normalizes a definition the way saving a definition draft does.
func NormalizeDefinitionForTest(definition *SpaceConfiguration) error {
	return normalizeSpaceConfiguration(definition)
}
