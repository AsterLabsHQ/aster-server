// Package panoramafixture connects integration tests to the production
// panorama query service without giving legacy packages a production dependency.
package panoramafixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

type (
	Service                    = querypanorama.Service
	ReadRevision               = panoramaquery.ReadRevision
	WorkItemRevision           = panoramaquery.WorkItemRevision
	RecordQueryFilter          = panoramaquery.RecordQueryFilter
	ViewOperations             = querypanorama.ViewOperations
	ViewQueryInput             = panoramaquery.ViewQueryInput
	ViewItem                   = panoramaquery.ViewItem
	ViewPage                   = panoramaquery.ViewPage
	MetricDateRange            = panoramaquery.MetricDateRange
	WorkloadTimelineNodeFilter = panoramaquery.WorkloadTimelineNodeFilter
	WorkloadTimelineDefaults   = panoramaquery.WorkloadTimelineDefaults
	WorkloadTimelineDay        = panoramaquery.WorkloadTimelineDay
	WorkloadTimelineInput      = panoramaquery.WorkloadTimelineInput
	PanoramaWorkloadTimeline   = panoramaquery.PanoramaWorkloadTimelinePage
	WorkloadTimelinePage       = panoramaquery.WorkloadTimelinePage
	WorkloadTimelineMember     = panoramaquery.WorkloadTimelineMember
	WorkloadTimelineItem       = panoramaquery.WorkloadTimelineItem
	WorkloadTimelineNodeTask   = panoramaquery.WorkloadTimelineNodeTask
	WorkloadTimelineSegment    = panoramaquery.WorkloadTimelineSegment
	WorkloadNavigationView     = panoramaquery.WorkloadNavigationView
	WorkloadViewPin            = panoramaquery.WorkloadViewPin
	WorkloadNavigation         = panoramaquery.WorkloadNavigation
	WorkloadSourceOptions      = panoramaquery.WorkloadSourceOptions
	WorkloadSourceOption       = panoramaquery.WorkloadSourceOption
	WorkloadSourceNode         = panoramaquery.WorkloadSourceNode
)

func New(conn *sql.DB) *Service {
	return querypanorama.NewService(platformdb.NewTxManager(conn))
}

func MemberSubject(tenantID, memberID string) (authz.Subject, error) {
	return authz.NewMemberSubject(tenantID, memberID)
}
