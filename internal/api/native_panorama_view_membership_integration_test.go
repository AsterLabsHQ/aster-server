package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/panoramafixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestFixedPanoramaViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	collaborator := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "全景评审工作台")
	must(t, err)
	first := viewFixtureLinkProject(t, repo, owner, "需求平台一")
	second := viewFixtureLinkProject(t, repo, owner, "需求平台二")
	for _, actor := range []testworld.Actor{collaborator, reader} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, actor.MemberID, "member")
		must(t, err)
		for _, project := range []definitioncontract.Project{first, second} {
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
	}
	team, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), home.ID, identity.CreateTenantPermissionGroupInput{
		Name: "跨项目评审协作者", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	issue := func(project definitioncontract.Project, title, priority string) viewscontract.PanoramaViewRecordRef {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)},
		}, "")
		must(t, err)
		return viewscontract.PanoramaViewRecordRef{ProjectID: project.ID, RecordID: item.ID}
	}
	firstItem := issue(first, "A selected first", "urgent")
	secondItem := issue(second, "B selected second", "urgent")
	filteredItem := issue(second, "D selected but filtered", "normal")
	issue(first, "0 not selected", "urgent")
	replacement := issue(second, "C add later", "urgent")
	private, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, first.ID, workitemcontract.CreateWorkItemInput{TypeID: "private-case", Title: "E hidden selected item"}, "")
	must(t, err)
	privateRef := viewscontract.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: private.ID}
	wrongType, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, first.ID, workitemcontract.CreateWorkItemInput{TypeID: "requirement", Title: "Wrong source type"}, "")
	must(t, err)
	wrongTypeRef := viewscontract.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: wrongType.ID}
	selected := []viewscontract.PanoramaViewRecordRef{firstItem, secondItem, filteredItem, privateRef}
	settings := viewscontract.PanoramaViewInput{
		Name: "跨项目固定评审集", SpaceID: home.ID, Visibility: "shared", Sort: "title_asc", Scope: "fixed", Records: &selected,
		Access: &viewscontract.ViewAccessSettings{Mode: "space", GroupGrants: []viewscontract.ViewAccessGroupGrant{{GroupID: team.ID, Role: "collaborator"}}},
		Sources: []viewscontract.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "bug"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &viewscontract.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}},
			{ProjectID: first.ID, TypeID: "private-case"},
		},
		Columns: []viewscontract.PanoramaViewColumn{{ID: "severity", Name: "紧急程度", Mappings: []viewscontract.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "bug", FieldID: "priority"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
		}}},
	}
	bad := settings
	wrongSelection := []viewscontract.PanoramaViewRecordRef{firstItem, wrongTypeRef}
	bad.Records = &wrongSelection
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), bad)
	requireViewStatus(t, err, http.StatusBadRequest)
	list, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, owner))
	must(t, err)
	if len(list) != 0 {
		t.Fatalf("invalid seed left saved panorama state: %+v", list)
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), settings)
	must(t, err)
	if view.Scope != "fixed" || !viewscontract.ValidPanoramaSettingsRevision(view.Revision) || view.Records != nil {
		t.Fatalf("fixed view stored or returned an invalid scope: %+v", view)
	}
	list, err = repo.Views.PanoramaViews(ctx, viewFixtureActor(t, reader))
	must(t, err)
	metadata, err := json.Marshal(list)
	must(t, err)
	if len(list) != 1 || list[0].Scope != "fixed" || list[0].CanEdit || strings.Contains(string(metadata), private.ID) || strings.Contains(string(metadata), `"records"`) {
		t.Fatalf("list exposed unfiltered membership: %s", metadata)
	}
	assertQuery := func(actor testworld.Actor, input panoramafixture.ViewQueryInput, want ...viewscontract.PanoramaViewRecordRef) panoramafixture.ViewPage {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, actor), view.ID, input)
		must(t, err)
		items := make([]viewscontract.PanoramaViewRecordRef, 0, len(page.Items))
		for _, item := range page.Items {
			items = append(items, viewscontract.PanoramaViewRecordRef{ProjectID: item.Project.ID, RecordID: item.Record.ID})
		}
		if !slices.Equal(items, want) {
			t.Fatalf("query for %s returned %+v, want %+v", actor.MemberID, items, want)
		}
		return page
	}
	base := panoramafixture.ViewQueryInput{}
	assertQuery(owner, base, firstItem, secondItem, privateRef)
	assertQuery(reader, base, firstItem, secondItem)
	assertQuery(reader, panoramafixture.ViewQueryInput{Search: "not selected"})
	assertQuery(reader, panoramafixture.ViewQueryInput{Search: "filtered"})
	operation := panoramafixture.ViewQueryInput{GroupColumnID: "severity", Filter: &panoramafixture.RecordQueryFilter{
		FieldID: "severity", Operator: "eq", Value: json.RawMessage(`"紧急"`),
	}}
	assertQuery(reader, operation, firstItem, secondItem)
	operation.Limit = 1
	page := assertQuery(reader, operation, firstItem)
	if page.NextCursor == "" {
		t.Fatal("fixed query did not yield a cursor for its second matching item")
	}
	operation.Cursor = page.NextCursor
	last := assertQuery(reader, operation, secondItem)
	if last.NextCursor != "" {
		t.Fatal("operation query counted items outside the fixed data set")
	}

	retained, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, viewscontract.PanoramaViewEditInput{Revision: view.Revision})
	must(t, err)
	if retained.Scope != "fixed" || retained.Revision != view.Revision {
		t.Fatalf("editing settings without changes lost the fixed scope: %+v", retained)
	}
	collaboratorView, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
	must(t, err)
	withoutPrivatePin, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, owner), view.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: view.Revision, RemoveRecords: []viewscontract.PanoramaViewRecordRef{privateRef},
	})
	must(t, err)
	if withoutPrivatePin.Revision == view.Revision {
		t.Fatal("owner's visible private pin did not change")
	}
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, owner), view.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: withoutPrivatePin.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{privateRef},
	})
	must(t, err)
	secondCollaboratorView, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
	must(t, err)
	if secondCollaboratorView.Revision != collaboratorView.Revision {
		t.Fatal("private pin updates changed the collaborator's membership revision")
	}
	change := viewscontract.PanoramaViewMembershipInput{Revision: collaboratorView.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{replacement},
		RemoveRecords: []viewscontract.PanoramaViewRecordRef{firstItem}}
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, reader), view.ID, change)
	requireViewStatus(t, err, http.StatusForbidden)
	invalid := change
	invalid.AddRecords = []viewscontract.PanoramaViewRecordRef{replacement, {ProjectID: second.ID, RecordID: firstItem.RecordID}}
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid = change
	invalid.RemoveRecords = []viewscontract.PanoramaViewRecordRef{privateRef}
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	assertQuery(collaborator, base, firstItem, secondItem)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT test_panorama_membership_rollback
		CHECK (event_type <> 'space.panorama_view_updated') NOT VALID`)
	must(t, err)
	if _, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, change); err == nil {
		t.Fatal("fixed membership was allowed to commit without its event")
	}
	assertQuery(collaborator, base, firstItem, secondItem)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT test_panorama_membership_rollback`)
	must(t, err)
	updated, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, change)
	must(t, err)
	if updated.Revision == collaboratorView.Revision || updated.Records != nil || !updated.CanEdit || updated.CanDelete {
		t.Fatalf("incorrect membership update response: %+v", updated)
	}
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, operation)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, change)
	requireViewStatus(t, err, http.StatusConflict)
	change.Revision = updated.Revision
	unchanged, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, change)
	must(t, err)
	if unchanged.Revision != updated.Revision {
		t.Fatalf("equivalent update advanced fixed membership revision: %+v", unchanged)
	}
	assertQuery(collaborator, base, secondItem, replacement)
	assertQuery(reader, panoramafixture.ViewQueryInput{Search: "not selected"})

	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), second.ID, secondItem.RecordID)
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), second.ID, secondItem.RecordID, lifecycleFixtureRevision(t, repo, owner, second.ID, secondItem.RecordID), true)
	must(t, err)
	assertQuery(reader, base, replacement)
	ownerAfterArchive, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
	must(t, err)
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, owner), view.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: ownerAfterArchive.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{secondItem},
	})
	requireViewStatus(t, err, http.StatusBadRequest)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), second.ID, secondItem.RecordID, lifecycleFixtureRevision(t, repo, owner, second.ID, secondItem.RecordID), false)
	must(t, err)
	assertQuery(reader, base, secondItem, replacement)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, reader.MemberID))
	assertQuery(reader, base)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, reader.MemberID, "viewer")
	must(t, err)
	assertQuery(reader, base, secondItem, replacement)

	current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
	must(t, err)
	reducedSources := []viewscontract.PanoramaViewSource{settings.Sources[0], settings.Sources[2]}
	reducedColumns := []viewscontract.PanoramaViewColumn{{ID: "severity", Name: "紧急程度", Mappings: settings.Columns[0].Mappings[:1]}}
	replacementSettings := viewscontract.PanoramaViewEditInput{Revision: current.Revision, Sources: &reducedSources, Columns: &reducedColumns}
	pruned, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, replacementSettings)
	must(t, err)
	assertQuery(owner, base, privateRef)
	replacementSettings.Revision = pruned.Revision
	replacementSettings.Sources, replacementSettings.Columns = &settings.Sources, &settings.Columns
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, replacementSettings)
	must(t, err)
	assertQuery(owner, base, privateRef)
	assertQuery(reader, base)
	var membershipRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM panorama_view_records WHERE (tenant_id,view_id)=($1,$2)`,
		owner.TenantID, view.ID).Scan(&membershipRows))
	if membershipRows != 1 {
		t.Fatalf("removed sources retained stale fixed membership: rows=%d", membershipRows)
	}
	assertMinimalPanoramaViewEvents(t, db, owner.TenantID, home.ID, view.ID, 6)
	emptySettings := settings
	emptySettings.Name, emptySettings.Visibility = "个人空白固定清单", "private"
	emptySettings.Access, emptySettings.Records = nil, nil
	empty, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), emptySettings)
	must(t, err)
	for _, input := range []panoramafixture.ViewQueryInput{base, {Filter: &panoramafixture.RecordQueryFilter{FieldID: "severity", Operator: "is_empty"}}} {
		page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, owner), empty.ID, input)
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("fixed view without selected items returned candidates: %+v", page)
		}
	}
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), empty.ID, base)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, owner), empty.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: empty.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{firstItem},
	})
	must(t, err)
	guardedSettings := settings
	guardedSettings.Name, guardedSettings.Records = "另一来源有独立默认查询", nil
	guardedSettings.Sources = settings.Sources[:2]
	guardedSettings.Columns = []viewscontract.PanoramaViewColumn{{ID: "second-severity", Name: "第二项目的紧急程度", Mappings: settings.Columns[0].Mappings[1:]}}
	guardedSettings.DefaultOperations = &viewscontract.PanoramaViewOperations{SortColumnID: "second-severity"}
	guarded, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), guardedSettings)
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, collaborator.MemberID))
	collaboratorGuarded, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), guarded.ID)
	must(t, err)
	projected, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), guarded.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: collaboratorGuarded.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{firstItem},
	})
	must(t, err)
	if projected.Revision == collaboratorGuarded.Revision || len(projected.Sources) != 1 ||
		projected.Sources[0].ProjectID != first.ID || len(projected.Columns) != 0 || projected.DefaultOperations != nil {
		t.Fatalf("membership response exposed unavailable source configuration: %+v", projected)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, collaborator.MemberID, "viewer")
	must(t, err)

	t.Run("waiting membership edit rechecks collaborator grant", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
		must(t, err)
		storedRevision := func() int64 {
			t.Helper()
			var revision int64
			must(t, db.QueryRowContext(ctx, `SELECT revision FROM panorama_views WHERE (tenant_id, id)=($1,$2)`, owner.TenantID, view.ID).Scan(&revision))
			return revision
		}
		beforeRevision := storedRevision()
		revoke, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer revoke.Rollback()
		var blocker int
		must(t, revoke.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_permission_groups WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, team.ID).Scan(&blocker))
		_, err = revoke.ExecContext(ctx, `DELETE FROM tenant_permission_group_members WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`,
			owner.TenantID, team.ID, collaborator.MemberID)
		must(t, err)
		done := make(chan error, 1)
		go func() {
			_, err := repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, collaborator), view.ID, viewscontract.PanoramaViewMembershipInput{
				Revision: current.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{firstItem},
			})
			done <- err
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
			case err := <-done:
				t.Fatalf("membership update finished while a group revocation was pending: %v", err)
			case <-ctx.Done():
				t.Fatal("membership update did not wait for the group lock")
			case <-poll.C:
			}
		}
		must(t, revoke.Commit())
		select {
		case err := <-done:
			requireViewStatus(t, err, http.StatusForbidden)
		case <-ctx.Done():
			t.Fatal("membership update never returned after the revocation")
		}
		after, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
		must(t, err)
		if after.CanEdit || after.Revision == current.Revision {
			t.Fatalf("revocation did not invalidate the collaborator's editing projection: %+v", after)
		}
		if afterRevision := storedRevision(); afterRevision != beforeRevision {
			t.Fatalf("revoked collaborator updated the view revision from %d to %d", beforeRevision, afterRevision)
		}
	})
	assertQuery(owner, base, privateRef)
}
