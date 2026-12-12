// Package panoramafixture connects integration tests to the production
// panorama query service without giving legacy packages a production dependency.
package panoramafixture

import (
	"database/sql"

	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Service                    = querypanorama.Service
	ReadRevision               = querypanorama.ReadRevision
	WorkItemRevision           = querypanorama.WorkItemRevision
	RecordQueryFilter          = querypanorama.RecordQueryFilter
	ViewOperations             = querypanorama.ViewOperations
	ViewQueryInput             = querypanorama.ViewQueryInput
	ViewItem                   = querypanorama.ViewItem
	ViewPage                   = querypanorama.ViewPage
	MetricDateRange            = querypanorama.MetricDateRange
	WorkCalendarDay            = querypanorama.WorkCalendarDay
	WorkloadTimelineNodeFilter = querypanorama.WorkloadTimelineNodeFilter
	WorkloadTimelineDefaults   = querypanorama.WorkloadTimelineDefaults
	WorkloadTimelineInput      = querypanorama.WorkloadTimelineInput
	PanoramaWorkloadTimeline   = querypanorama.PanoramaWorkloadTimelinePage
	WorkloadTimelinePage       = querypanorama.WorkloadTimelinePage
	WorkloadTimelineMember     = querypanorama.WorkloadTimelineMember
	WorkloadTimelineItem       = querypanorama.WorkloadTimelineItem
	WorkloadTimelineNodeTask   = querypanorama.WorkloadTimelineNodeTask
	WorkloadTimelineSegment    = querypanorama.WorkloadTimelineSegment
	WorkloadNavigationView     = querypanorama.WorkloadNavigationView
	WorkloadViewPin            = querypanorama.WorkloadViewPin
	WorkloadNavigation         = querypanorama.WorkloadNavigation
	WorkloadSourceOptions      = querypanorama.WorkloadSourceOptions
	WorkloadSourceOption       = querypanorama.WorkloadSourceOption
	WorkloadSourceNode         = querypanorama.WorkloadSourceNode
)

func New(conn *sql.DB) *Service {
	return querypanorama.NewService(platformdb.NewTxManager(conn))
}

func MemberSubject(tenantID, memberID string) (authz.Subject, error) {
	return authz.NewMemberSubject(tenantID, memberID)
}
