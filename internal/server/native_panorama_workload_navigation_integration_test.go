package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadNavigationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "系统排期导航")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, reader.MemberID, "member")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, projectfixture.NodeFlowDefinition())
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "导航来源", SpaceID: space.ID}, release)
	must(t, err)
	defaults := &viewsmodel.PanoramaWorkloadTimelineDefaults{Scope: "personal"}
	base := viewsmodel.PanoramaViewInput{SpaceID: space.ID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}}, WorkloadTimelineDefaults: defaults}
	create := func(name, visibility string, hasDefaults bool) viewsmodel.PanoramaView {
		t.Helper()
		input := base
		input.Name, input.Visibility = name, visibility
		if !hasDefaults {
			input.WorkloadTimelineDefaults = nil
		}
		view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), input)
		must(t, err)
		return view
	}
	central := create("A 团队排期", "shared", true)
	other := create("B 部门排期", "shared", true)
	table := create("普通列表", "shared", false)
	private := create("私人排期", "private", true)
	setPublished := func(actor testworld.Actor, id string, revision viewsmodel.PanoramaSettingsRevision, published bool) (viewsmodel.PanoramaWorkloadNavigationPublication, error) {
		return repo.Views.SetPanoramaWorkloadNavigation(ctx, viewFixtureActor(t, actor), id, viewsmodel.PanoramaWorkloadNavigationPublication{Revision: revision, Published: published})
	}
	nav := func(systemIDs, personalIDs []string) panoramafixture.WorkloadNavigation {
		t.Helper()
		page, err := repo.Panorama.PanoramaWorkloadNavigation(ctx, viewFixtureSubject(t, reader), space.ID)
		must(t, err)
		system := make([]string, 0, len(page.System))
		personal := make([]string, 0, len(page.Personal))
		for _, view := range page.System {
			if view.SpaceID != space.ID || view.Name == "" {
				t.Fatalf("invalid system navigation projection: %+v", view)
			}
			system = append(system, view.ViewID)
		}
		for _, view := range page.Personal {
			personal = append(personal, view.ViewID)
		}
		if !slices.Equal(system, systemIDs) || !slices.Equal(personal, personalIDs) {
			t.Fatalf("unexpected navigation: system %v, personal %v, want %v and %v", system, personal, systemIDs, personalIDs)
		}
		return page
	}
	pin, err := repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), central.ID)
	must(t, err)
	nav(nil, []string{central.ID})
	_, err = repo.Panorama.PanoramaWorkloadNavigation(ctx, viewFixtureSubject(t, outsider), space.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = setPublished(reader, central.ID, central.Revision, true)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	app := testworld.Actor{TenantID: admin.TenantID, AppID: "workload-navigation-app"}
	_, err = repo.Panorama.PanoramaWorkloadNavigation(ctx, viewFixtureSubject(t, app), space.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = setPublished(app, central.ID, central.Revision, true)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = setPublished(admin, table.ID, table.Revision, true)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_navigation_ineligible")
	_, err = setPublished(admin, private.ID, private.Revision, true)
	requireViewStatus(t, err, http.StatusBadRequest)

	first, err := setPublished(admin, central.ID, central.Revision, true)
	must(t, err)
	if !first.Published || first.Revision == central.Revision {
		t.Fatalf("publication did not advance shared view revision: %+v", first)
	}
	repeat, err := setPublished(admin, central.ID, first.Revision, true)
	must(t, err)
	if repeat != first {
		t.Fatalf("idempotent publish advanced the revision: %+v", repeat)
	}
	_, err = setPublished(admin, central.ID, central.Revision, false)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	listedOther, err := setPublished(admin, other.ID, other.Revision, true)
	must(t, err)
	nav([]string{central.ID, other.ID}, nil)
	pins, err := repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, reader), space.ID)
	must(t, err)
	if len(pins) != 1 || pins[0] != pin {
		t.Fatalf("navigation de-duplication rewrote the backing pin: %+v", pins)
	}
	_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, reader), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	projected, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), central.ID)
	must(t, err)
	if !projected.WorkloadNavigationPublished || projected.CanEdit || len(projected.Sources) != 0 {
		t.Fatalf("system navigation widened view administration or source disclosure: %+v", projected)
	}
	newName := "Z 团队排期"
	edit := viewsmodel.PanoramaViewEditInput{Name: &newName, Revision: first.Revision}
	renamed, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), central.ID, edit)
	must(t, err)
	page := nav([]string{other.ID, central.ID}, nil)
	if page.System[1].Name != newName || renamed.Revision == first.Revision {
		t.Fatalf("navigation did not reflect the live view: %+v", page.System[1])
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id)=($1,$2)
		AND payload->'resource'->>'id'=$3`, admin.TenantID, space.ID, central.ID).Scan(&events))
	if events != 3 {
		t.Fatalf("view create, publish, and rename should each emit one event: %d", events)
	}

	setAccess := func(settings viewsmodel.ViewAccessSettings) viewsmodel.PanoramaSettingsRevision {
		t.Helper()
		current, err := repo.Views.PanoramaViewAccess(ctx, viewFixtureActor(t, admin), central.ID)
		must(t, err)
		_, err = repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, admin), central.ID, viewsmodel.PanoramaViewAccessInput{Revision: current.Revision, ViewAccessSettings: settings})
		must(t, err)
		view, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), central.ID)
		must(t, err)
		return view.Revision
	}
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitybiz.CreateTenantPermissionGroupInput{Name: "排期协作组", MemberIDs: []string{reader.MemberID}})
	must(t, err)
	revision := setAccess(viewsmodel.ViewAccessSettings{Mode: "space", GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: group.ID, Role: "collaborator"}}})
	nav([]string{other.ID}, []string{central.ID})
	assertWithdrawn := func(revision viewsmodel.PanoramaSettingsRevision) {
		t.Helper()
		view, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), central.ID)
		must(t, err)
		if view.WorkloadNavigationPublished || view.Revision != revision {
			t.Fatalf("access change did not clear publication in the same revision: %+v", view)
		}
	}
	assertWithdrawn(revision)
	_, err = setPublished(reader, central.ID, revision, true)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = setPublished(admin, central.ID, revision, true)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_navigation_ineligible")
	// Saving the access change did not publish a subsequent restricted view.
	revision = setAccess(viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{}})
	nav([]string{other.ID}, nil)
	_, err = setPublished(admin, central.ID, revision, true)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_navigation_ineligible")
	revision = setAccess(viewsmodel.ViewAccessSettings{Mode: "space"})
	nav([]string{other.ID}, []string{central.ID})
	republished, err := setPublished(admin, central.ID, revision, true)
	must(t, err)
	restricted := viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}}
	revision = setAccess(restricted)
	assertWithdrawn(revision)
	nav([]string{other.ID}, []string{central.ID})
	revision = setAccess(viewsmodel.ViewAccessSettings{Mode: "space"})
	nav([]string{other.ID}, []string{central.ID})
	republished, err = setPublished(admin, central.ID, revision, true)
	must(t, err)
	edit.Revision, edit.WorkloadTimelineDefaults = republished.Revision, &viewsmodel.PanoramaWorkloadTimelineDefaults{}
	cleared, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), central.ID, edit)
	must(t, err)
	if cleared.WorkloadNavigationPublished || cleared.Revision == republished.Revision {
		t.Fatalf("clearing settings failed to withdraw navigation in the same revision: %+v", cleared)
	}
	nav([]string{other.ID}, nil)
	edit.Revision, edit.WorkloadTimelineDefaults = cleared.Revision, defaults
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), central.ID, edit)
	must(t, err)
	page = nav([]string{other.ID}, []string{central.ID})
	if !page.Personal[0].PinnedAt.Equal(pin.PinnedAt) {
		t.Fatalf("original pin timestamp lost on restoring settings: %+v", page.Personal[0])
	}
	removed, err := setPublished(admin, other.ID, listedOther.Revision, false)
	must(t, err)
	if removed.Published || removed.Revision == listedOther.Revision {
		t.Fatalf("system navigation withdrawal did not advance revision: %+v", removed)
	}
	nav(nil, []string{central.ID})
}
