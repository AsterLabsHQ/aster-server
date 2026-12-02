package store

import (
	"context"
	"time"
)

// ValidateDefinitionForTest normalizes and validates a definition the way publishing a project
// definition draft does before it reads the database.
func ValidateDefinitionForTest(definition *ProjectDefinition) error {
	if err := normalizeProjectDefinition(definition); err != nil {
		return err
	}
	return validateProjectPublication(*definition)
}

// NormalizeDefinitionForTest normalizes a definition the way saving a definition draft does.
func NormalizeDefinitionForTest(definition *ProjectDefinition) error {
	return normalizeProjectDefinition(definition)
}

// RunNextRecordImportWithBudgetForTest runs a single record import batch with
// explicit row-count and lock-hold time budget limits.
func (s *Store) RunNextRecordImportWithBudgetForTest(ctx context.Context, batchSize int, timeBudget time.Duration) (bool, error) {
	return s.runNextRecordImportWithLimits(ctx, batchSize, timeBudget)
}
