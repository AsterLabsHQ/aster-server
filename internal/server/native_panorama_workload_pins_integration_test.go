package server_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadViewPinsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	other := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "排期收藏空间")
	must(t, err)
	separate, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "独立收藏空间")
	must(t, err)
	for _, member := range []testworld.Actor{reader, other} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, member.MemberID, "member")
		must(t, err)
	}
	release := publishViewFixtureTemplate(t, repo, owner, home.ID, projectfixture.NodeFlowDefinition())
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "收藏验证项目", SpaceID: home.ID}, release)
	must(t, err)
	access := viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}}
	input := viewsmodel.PanoramaViewInput{
		Name: "团队排期", SpaceID: home.ID, Visibility: "shared", Access: &access,
		Sources:                  []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
		WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{Scope: "personal"},
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), input)
	must(t, err)
	secondInput := input
	secondInput.Name, secondInput.Access = "部门排期", nil
	second, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), secondInput)
	must(t, err)
	tableInput := secondInput
	tableInput.Name, tableInput.WorkloadTimelineDefaults = "普通全景列表", nil
	table, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), tableInput)
	must(t, err)
	list := func(actor testworld.Actor, spaceID string) []viewsmodel.PanoramaWorkloadViewPin {
		t.Helper()
		pins, err := repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, actor), spaceID)
		must(t, err)
		return pins
	}
	assertIDs := func(pins []viewsmodel.PanoramaWorkloadViewPin, expected ...string) {
		t.Helper()
		ids := make([]string, 0, len(pins))
		for _, pin := range pins {
			ids = append(ids, pin.ViewID)
		}
		if !slices.Equal(ids, expected) {
			t.Fatalf("unexpected personal pin order: %v, want %v", ids, expected)
		}
	}
	assertIDs(list(reader, home.ID))
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, other), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), table.ID)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	_, err = repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, reader), separate.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	application := testworld.Actor{TenantID: owner.TenantID, AppID: "pins-integration-app"}
	_, err = repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, application), home.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, application), view.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, repo.Views.UnpinPanoramaWorkloadView(ctx, viewFixtureActor(t, application), view.ID), http.StatusForbidden, "application_operation_forbidden")

	type pinResult struct {
		pin viewsmodel.PanoramaWorkloadViewPin
		err error
	}
	results := make(chan pinResult, 2)
	for range 2 {
		go func() {
			pin, err := repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID)
			results <- pinResult{pin: pin, err: err}
		}()
	}
	a, b := <-results, <-results
	must(t, a.err)
	must(t, b.err)
	if a.pin.ViewID != view.ID || a.pin.SpaceID != home.ID || a.pin.Name != view.Name || a.pin.PinnedAt.IsZero() || !a.pin.PinnedAt.Equal(b.pin.PinnedAt) {
		t.Fatalf("concurrent retry did not preserve original personal pin: %+v %+v", a.pin, b.pin)
	}
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), second.ID)
	must(t, err)
	assertIDs(list(reader, home.ID), second.ID, view.ID)
	assertIDs(list(other, home.ID))
	assertIDs(list(owner, separate.ID))
	_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, reader), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	updated, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
	must(t, err)
	if updated.Revision != view.Revision {
		t.Fatalf("personal pin changed shared view revision: %q", updated.Revision)
	}
	var eventCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox
		WHERE (tenant_id,space_id)=($1,$2) AND payload->'resource'->>'id'=$3`, owner.TenantID, home.ID, view.ID).Scan(&eventCount))
	if eventCount != 1 {
		t.Fatalf("personal pins emitted shared configuration events: %d", eventCount)
	}

	setAccess := func(settings viewsmodel.ViewAccessSettings) viewsmodel.PanoramaSettingsRevision {
		t.Helper()
		acl, err := repo.Views.PanoramaViewAccess(ctx, viewFixtureActor(t, owner), view.ID)
		must(t, err)
		_, err = repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.PanoramaViewAccessInput{Revision: acl.Revision, ViewAccessSettings: settings})
		must(t, err)
		current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
		must(t, err)
		return current.Revision
	}
	withdrawn := viewsmodel.ViewAccessSettings{Mode: "restricted"}
	if ok := t.Run("waiting pin rechecks withdrawn view grant", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		change, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer change.Rollback()
		var blocker int
		must(t, change.QueryRowContext(ctx, `UPDATE panorama_views SET revision=revision+1 WHERE (tenant_id,id)=($1,$2)
			RETURNING pg_backend_pid()`, owner.TenantID, view.ID).Scan(&blocker))
		_, err = change.ExecContext(ctx, `DELETE FROM panorama_view_member_grants
			WHERE (tenant_id,view_id,member_id)=($1,$2,$3)`, owner.TenantID, view.ID, reader.MemberID)
		must(t, err)
		finished := make(chan error, 1)
		go func() {
			_, err := repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID)
			finished <- err
		}()
		poll := time.NewTicker(20 * time.Millisecond)
		defer poll.Stop()
		for {
			var waiting bool
			must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
			if waiting {
				break
			}
			select {
			case err := <-finished:
				t.Fatalf("pin completed before the grant change committed: %v", err)
			case <-ctx.Done():
				t.Fatalf("pin did not wait for the view update: %v", ctx.Err())
			case <-poll.C:
			}
		}
		must(t, change.Commit())
		select {
		case err := <-finished:
			requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
		case <-ctx.Done():
			t.Fatalf("pin did not recheck the grant after commit: %v", ctx.Err())
		}
	}); !ok {
		return
	}
	assertIDs(list(reader, home.ID), second.ID)
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	revision := setAccess(access)
	restored := list(reader, home.ID)
	assertIDs(restored, second.ID, view.ID)
	if !restored[1].PinnedAt.Equal(a.pin.PinnedAt) {
		t.Fatalf("restored access lost the original pin timestamp: %+v", restored[1])
	}
	name := "已改名的团队排期"
	edit := viewsmodel.PanoramaViewEditInput{Revision: revision, Name: &name, WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{}}
	cleared, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, edit)
	must(t, err)
	assertIDs(list(reader, home.ID), second.ID)
	edit.Revision, edit.WorkloadTimelineDefaults = cleared.Revision, input.WorkloadTimelineDefaults
	renamed, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, edit)
	must(t, err)
	restored = list(reader, home.ID)
	assertIDs(restored, second.ID, view.ID)
	if restored[1].Name != renamed.Name || !restored[1].PinnedAt.Equal(a.pin.PinnedAt) {
		t.Fatalf("pin did not show live renamed view: %+v", restored[1])
	}
	setAccess(withdrawn)
	must(t, repo.Views.UnpinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID))
	must(t, repo.Views.UnpinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID))
	must(t, repo.Views.UnpinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), "missing-workload-view"))
	revision = setAccess(access)
	assertIDs(list(reader, home.ID), second.ID)
	newPin, err := repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, revision))
	assertIDs(list(reader, home.ID), second.ID)
	var remaining int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM panorama_workload_view_pins WHERE tenant_id=$1 AND view_id=$2`, owner.TenantID, view.ID).Scan(&remaining))
	if remaining != 1 {
		t.Fatalf("soft deletion lost the original pin: %d", remaining)
	}
	bin, err := repo.Views.PanoramaViewRecycleBin(ctx, viewFixtureActor(t, owner), home.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != view.ID {
		t.Fatalf("deleted view missing from recycle bin: %+v", bin)
	}
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, owner), home.ID, view.ID, bin.Items[0].Revision)
	must(t, err)
	visible := list(reader, home.ID)
	assertIDs(visible, view.ID, second.ID)
	if !visible[0].PinnedAt.Equal(newPin.PinnedAt) {
		t.Fatalf("restoring a view changed the original pin time: %+v", visible[0])
	}
}
