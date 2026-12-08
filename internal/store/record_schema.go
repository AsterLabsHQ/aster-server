package store

import (
	"slices"

	"ones.local/backend/internal/workitemkit"
)

type (
	ProjectRecordSchema  = workitemkit.ProjectRecordSchema
	RecordSchemaType     = workitemkit.RecordSchemaType
	RecordSchemaWorkflow = workitemkit.RecordSchemaWorkflow
)

func matchesGroupIDs(active, required []string) bool {
	return slices.ContainsFunc(required, func(id string) bool { return slices.Contains(active, id) })
}
