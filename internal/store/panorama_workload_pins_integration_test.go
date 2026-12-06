package store_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestPanoramaWorkloadViewPinsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	other := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	home, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "排期收藏空间")
	must(t, err)
	separate, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "独立收藏空间")
	must(t, err)
	for _, member := range []store.Principal{reader, other} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), home.ID, member.MemberID, "member")
		must(t, err)
	}
	release := publishDefinitionFixture(t, repo, owner, home.ID, nodeFlowConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "收藏验证项目", SpaceID: home.ID}, release.Revision)
	must(t, err)
	access := store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}}
	input := store.PanoramaViewInput{
		Name: "团队排期", SpaceID: home.ID, Visibility: "shared", Access: &access,
		Sources:                  []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
		WorkloadTimelineDefaults: &store.PanoramaWorkloadTimelineDefaults{Scope: "personal"},
	}
	view, err := repo.CreatePanoramaView(ctx, owner, input)
	must(t, err)
	secondInput := input
	secondInput.Name, secondInput.Access = "部门排期", nil
	second, err := repo.CreatePanoramaView(ctx, owner, secondInput)
	must(t, err)
	tableInput := secondInput
	tableInput.Name, tableInput.WorkloadTimelineDefaults = "普通全景列表", nil
	table, err := repo.CreatePanoramaView(ctx, owner, tableInput)
	must(t, err)
	list := func(actor store.Principal, spaceID string) []store.PanoramaWorkloadViewPin {
		t.Helper()
		pins, err := repo.PanoramaWorkloadViewPins(ctx, actor, spaceID)
		must(t, err)
		return pins
	}
	assertIDs := func(pins []store.PanoramaWorkloadViewPin, expected ...string) {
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
	_, err = repo.PinPanoramaWorkloadView(ctx, other, view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.PinPanoramaWorkloadView(ctx, reader, table.ID)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	_, err = repo.PanoramaWorkloadViewPins(ctx, reader, separate.ID)
	requireStatus(t, err, http.StatusNotFound)
	application := store.Principal{TenantID: owner.TenantID, AppID: "pins-integration-app"}
	_, err = repo.PanoramaWorkloadViewPins(ctx, application, home.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.PinPanoramaWorkloadView(ctx, application, view.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, repo.UnpinPanoramaWorkloadView(ctx, application, view.ID), http.StatusForbidden, "application_operation_forbidden")

	type pinResult struct {
		pin store.PanoramaWorkloadViewPin
		err error
	}
	results := make(chan pinResult, 2)
	for range 2 {
		go func() {
			pin, err := repo.PinPanoramaWorkloadView(ctx, reader, view.ID)
			results <- pinResult{pin: pin, err: err}
		}()
	}
	a, b := <-results, <-results
	must(t, a.err)
	must(t, b.err)
	if a.pin.ViewID != view.ID || a.pin.SpaceID != home.ID || a.pin.Name != view.Name || a.pin.PinnedAt.IsZero() || !a.pin.PinnedAt.Equal(b.pin.PinnedAt) {
		t.Fatalf("concurrent retry did not preserve original personal pin: %+v %+v", a.pin, b.pin)
	}
	_, err = repo.PinPanoramaWorkloadView(ctx, reader, second.ID)
	must(t, err)
	assertIDs(list(reader, home.ID), second.ID, view.ID)
	assertIDs(list(other, home.ID))
	assertIDs(list(owner, separate.ID))
	_, err = repo.Config(ctx, reader, project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	updated, err := repo.PanoramaView(ctx, owner, view.ID)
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

	setAccess := func(settings store.ViewAccessSettings) store.PanoramaSettingsRevision {
		t.Helper()
		acl, err := repo.PanoramaViewAccess(ctx, owner, view.ID)
		must(t, err)
		_, err = repo.UpdatePanoramaViewAccess(ctx, owner, view.ID, store.PanoramaViewAccessInput{Revision: acl.Revision, ViewAccessSettings: settings})
		must(t, err)
		current, err := repo.PanoramaView(ctx, owner, view.ID)
		must(t, err)
		return current.Revision
	}
	withdrawn := store.ViewAccessSettings{Mode: "restricted"}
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
			_, err := repo.PinPanoramaWorkloadView(ctx, reader, view.ID)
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
	_, err = repo.PinPanoramaWorkloadView(ctx, reader, view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	revision := setAccess(access)
	restored := list(reader, home.ID)
	assertIDs(restored, second.ID, view.ID)
	if !restored[1].PinnedAt.Equal(a.pin.PinnedAt) {
		t.Fatalf("restored access lost the original pin timestamp: %+v", restored[1])
	}
	name := "已改名的团队排期"
	edit := store.PanoramaViewEditInput{Revision: revision, Name: &name, WorkloadTimelineDefaults: &store.PanoramaWorkloadTimelineDefaults{}}
	cleared, err := repo.UpdatePanoramaView(ctx, owner, view.ID, edit)
	must(t, err)
	assertIDs(list(reader, home.ID), second.ID)
	edit.Revision, edit.WorkloadTimelineDefaults = cleared.Revision, input.WorkloadTimelineDefaults
	renamed, err := repo.UpdatePanoramaView(ctx, owner, view.ID, edit)
	must(t, err)
	restored = list(reader, home.ID)
	assertIDs(restored, second.ID, view.ID)
	if restored[1].Name != renamed.Name || !restored[1].PinnedAt.Equal(a.pin.PinnedAt) {
		t.Fatalf("pin did not show live renamed view: %+v", restored[1])
	}
	setAccess(withdrawn)
	must(t, repo.UnpinPanoramaWorkloadView(ctx, reader, view.ID))
	must(t, repo.UnpinPanoramaWorkloadView(ctx, reader, view.ID))
	must(t, repo.UnpinPanoramaWorkloadView(ctx, reader, "missing-workload-view"))
	revision = setAccess(access)
	assertIDs(list(reader, home.ID), second.ID)
	newPin, err := repo.PinPanoramaWorkloadView(ctx, reader, view.ID)
	must(t, err)
	must(t, repo.DeletePanoramaView(ctx, owner, view.ID, revision))
	assertIDs(list(reader, home.ID), second.ID)
	var remaining int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM panorama_workload_view_pins WHERE tenant_id=$1 AND view_id=$2`, owner.TenantID, view.ID).Scan(&remaining))
	if remaining != 1 {
		t.Fatalf("soft deletion lost the original pin: %d", remaining)
	}
	bin, err := repo.PanoramaViewRecycleBin(ctx, owner, home.ID, store.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != view.ID {
		t.Fatalf("deleted view missing from recycle bin: %+v", bin)
	}
	_, err = repo.RestorePanoramaViewFromRecycleBin(ctx, owner, home.ID, view.ID, bin.Items[0].Revision)
	must(t, err)
	visible := list(reader, home.ID)
	assertIDs(visible, view.ID, second.ID)
	if !visible[0].PinnedAt.Equal(newPin.PinnedAt) {
		t.Fatalf("restoring a view changed the original pin time: %+v", visible[0])
	}
}
