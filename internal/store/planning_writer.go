package store

import (
	"errors"

	"ones.local/backend/internal/planningkit"
)

var (
	errMissingPlanningWriter  = errors.New("planning transaction writer is required")
	defaultTestPlanningWriter planningkit.DateRuleBindingsWriter
)

// WithPlanningWriter injects transaction-bound cross-project date-rule binding
// locking and persistence owned by the planning domain into legacy Store
// project creation transactions.
func WithPlanningWriter(writer planningkit.DateRuleBindingsWriter) StoreOption {
	return func(s *Store) { s.planningWriter = writer }
}

func (s *Store) planningWriterOrErr() (planningkit.DateRuleBindingsWriter, error) {
	writer := s.planningWriter
	if writer == nil {
		writer = defaultTestPlanningWriter
	}
	if writer == nil {
		return nil, errMissingPlanningWriter
	}
	return writer, nil
}
