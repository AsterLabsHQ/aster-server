package definition

import "time"

type ProjectConfigurationAuditQuery = SpaceAuditQuery

type ProjectConfigurationAuditEntry struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"`
	OccurredAt time.Time          `json:"occurredAt"`
	Actor      SpaceAuditActor    `json:"actor"`
	Resource   SpaceAuditResource `json:"resource"`
}

type ProjectConfigurationAuditPage struct {
	Items      []ProjectConfigurationAuditEntry `json:"items"`
	NextCursor string                           `json:"nextCursor,omitempty"`
}

type ProjectConfigurationAuditDetail struct {
	ProjectConfigurationAuditEntry
	Details map[string]any `json:"details"`
}
