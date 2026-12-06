package store_test

import (
	"context"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func panoramaTestService(repo *store.Store) *panoramafixture.Service {
	return panoramafixture.New(store.OpenPlatformDBForTest(repo))
}

func panoramaTestSubject(actor store.Principal) authz.Subject {
	if actor.IsApplication() {
		installationID := actor.InstallationID
		if installationID == "" {
			installationID = "test-installation"
		}
		if subject, err := authz.NewInstallationSubject(actor.TenantID, actor.AppID, installationID); err == nil {
			return subject
		}
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return authz.Subject{}
	}
	return subject
}

func queryPanoramaView(repo *store.Store, ctx context.Context, actor store.Principal, viewID string, input panoramafixture.ViewQueryInput) (panoramafixture.ViewPage, error) {
	return panoramaTestService(repo).QueryPanoramaView(ctx, panoramaTestSubject(actor), viewID, input)
}

func queryPanoramaWorkloadTimeline(repo *store.Store, ctx context.Context, actor store.Principal, viewID string, input panoramafixture.WorkloadTimelineInput) (panoramafixture.PanoramaWorkloadTimeline, error) {
	return panoramaTestService(repo).QueryPanoramaWorkloadTimeline(ctx, panoramaTestSubject(actor), viewID, input)
}

func querySpaceWorkloadTimeline(repo *store.Store, ctx context.Context, actor store.Principal, spaceID string, input panoramafixture.WorkloadTimelineInput) (panoramafixture.WorkloadTimelinePage, error) {
	return panoramaTestService(repo).QuerySpaceWorkloadTimeline(ctx, panoramaTestSubject(actor), spaceID, input)
}

func panoramaWorkloadNavigation(repo *store.Store, ctx context.Context, actor store.Principal, spaceID string) (panoramafixture.WorkloadNavigation, error) {
	return panoramaTestService(repo).PanoramaWorkloadNavigation(ctx, panoramaTestSubject(actor), spaceID)
}

func panoramaWorkloadSourceOptions(repo *store.Store, ctx context.Context, actor store.Principal, projectID string) (panoramafixture.WorkloadSourceOptions, error) {
	return panoramaTestService(repo).PanoramaWorkloadSourceOptions(ctx, panoramaTestSubject(actor), projectID)
}
