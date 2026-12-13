package panorama

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Reader defines read-only panorama queries.
type Reader interface {
	QueryPanoramaView(ctx context.Context, subject authz.Subject, viewID string, input ViewQueryInput) (ViewPage, error)
	QueryPanoramaWorkloadTimeline(ctx context.Context, subject authz.Subject, viewID string, input WorkloadTimelineInput) (PanoramaWorkloadTimelinePage, error)
	QuerySpaceWorkloadTimeline(ctx context.Context, subject authz.Subject, spaceID string, input WorkloadTimelineInput) (WorkloadTimelinePage, error)
	PanoramaWorkloadNavigation(ctx context.Context, subject authz.Subject, spaceID string) (WorkloadNavigation, error)
	PanoramaWorkloadSourceOptions(ctx context.Context, subject authz.Subject, projectID string) (WorkloadSourceOptions, error)
}
