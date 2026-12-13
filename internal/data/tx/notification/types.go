package notification

import "database/sql"

// MetricDigestRequest contains the revision coordinates of a leased channel delivery.
type MetricDigestRequest struct {
	TenantID, ProjectID, SpaceID, InstallationID, PublisherID string
	AuthorizationID                                           int64
	Action                                                    []byte
	Title                                                     string
	ScheduledFor                                              sql.NullTime
}
