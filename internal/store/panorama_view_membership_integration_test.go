package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestFixedPanoramaViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	collaborator := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	reader := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	home, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "全景评审工作台")
	must(t, err)
	first := createLinkTestProject(t, repo, owner, "需求平台一")
	second := createLinkTestProject(t, repo, owner, "需求平台二")
	for _, actor := range []store.Principal{collaborator, reader} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), home.ID, actor.MemberID, "member")
		must(t, err)
		for _, project := range []store.Project{first, second} {
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
	}
	team, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), home.ID, store.CreateTenantPermissionGroupInput{
		Name: "跨项目评审协作者", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	issue := func(project store.Project, title, priority string) store.PanoramaViewRecordRef {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)},
		}, "")
		must(t, err)
		return store.PanoramaViewRecordRef{ProjectID: project.ID, RecordID: item.ID}
	}
	firstItem := issue(first, "A selected first", "urgent")
	secondItem := issue(second, "B selected second", "urgent")
	filteredItem := issue(second, "D selected but filtered", "normal")
	issue(first, "0 not selected", "urgent")
	replacement := issue(second, "C add later", "urgent")
	private, err := createRecordForTest(repo, ctx, owner, first.ID, store.CreateRecordInput{TypeID: "private-case", Title: "E hidden selected item"}, "")
	must(t, err)
	privateRef := store.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: private.ID}
	wrongType, err := createRecordForTest(repo, ctx, owner, first.ID, store.CreateRecordInput{TypeID: "requirement", Title: "Wrong source type"}, "")
	must(t, err)
	wrongTypeRef := store.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: wrongType.ID}
	selected := []store.PanoramaViewRecordRef{firstItem, secondItem, filteredItem, privateRef}
	settings := store.PanoramaViewInput{
		Name: "跨项目固定评审集", SpaceID: home.ID, Visibility: "shared", Sort: "title_asc", Scope: "fixed", Records: &selected,
		Access: &store.ViewAccessSettings{Mode: "space", GroupGrants: []store.ViewAccessGroupGrant{{GroupID: team.ID, Role: "collaborator"}}},
		Sources: []store.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "bug"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &store.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}},
			{ProjectID: first.ID, TypeID: "private-case"},
		},
		Columns: []store.PanoramaViewColumn{{ID: "severity", Name: "紧急程度", Mappings: []store.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "bug", FieldID: "priority"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
		}}},
	}
	bad := settings
	wrongSelection := []store.PanoramaViewRecordRef{firstItem, wrongTypeRef}
	bad.Records = &wrongSelection
	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), bad)
	requireStatus(t, err, http.StatusBadRequest)
	list, err := viewsServiceForTest(repo).PanoramaViews(ctx, viewsActorForTest(owner))
	must(t, err)
	if len(list) != 0 {
		t.Fatalf("invalid seed left saved panorama state: %+v", list)
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), settings)
	must(t, err)
	if view.Scope != "fixed" || !store.ValidPanoramaSettingsRevision(view.Revision) || view.Records != nil {
		t.Fatalf("fixed view stored or returned an invalid scope: %+v", view)
	}
	list, err = viewsServiceForTest(repo).PanoramaViews(ctx, viewsActorForTest(reader))
	must(t, err)
	metadata, err := json.Marshal(list)
	must(t, err)
	if len(list) != 1 || list[0].Scope != "fixed" || list[0].CanEdit || strings.Contains(string(metadata), private.ID) || strings.Contains(string(metadata), `"records"`) {
		t.Fatalf("list exposed unfiltered membership: %s", metadata)
	}
	assertQuery := func(actor store.Principal, input panoramafixture.ViewQueryInput, want ...store.PanoramaViewRecordRef) panoramafixture.ViewPage {
		t.Helper()
		page, err := queryPanoramaView(repo, ctx, actor, view.ID, input)
		must(t, err)
		items := make([]store.PanoramaViewRecordRef, 0, len(page.Items))
		for _, item := range page.Items {
			items = append(items, store.PanoramaViewRecordRef{ProjectID: item.Project.ID, RecordID: item.Record.ID})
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

	retained, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewEditInput{Revision: view.Revision})
	must(t, err)
	if retained.Scope != "fixed" || retained.Revision != view.Revision {
		t.Fatalf("editing settings without changes lost the fixed scope: %+v", retained)
	}
	collaboratorView, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(collaborator), view.ID)
	must(t, err)
	withoutPrivatePin, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewMembershipInput{
		Revision: view.Revision, RemoveRecords: []store.PanoramaViewRecordRef{privateRef},
	})
	must(t, err)
	if withoutPrivatePin.Revision == view.Revision {
		t.Fatal("owner's visible private pin did not change")
	}
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewMembershipInput{
		Revision: withoutPrivatePin.Revision, AddRecords: []store.PanoramaViewRecordRef{privateRef},
	})
	must(t, err)
	secondCollaboratorView, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(collaborator), view.ID)
	must(t, err)
	if secondCollaboratorView.Revision != collaboratorView.Revision {
		t.Fatal("private pin updates changed the collaborator's membership revision")
	}
	change := store.PanoramaViewMembershipInput{Revision: collaboratorView.Revision, AddRecords: []store.PanoramaViewRecordRef{replacement},
		RemoveRecords: []store.PanoramaViewRecordRef{firstItem}}
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(reader), view.ID, change)
	requireStatus(t, err, http.StatusForbidden)
	invalid := change
	invalid.AddRecords = []store.PanoramaViewRecordRef{replacement, {ProjectID: second.ID, RecordID: firstItem.RecordID}}
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, invalid)
	requireStatus(t, err, http.StatusBadRequest)
	invalid = change
	invalid.RemoveRecords = []store.PanoramaViewRecordRef{privateRef}
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, invalid)
	requireStatus(t, err, http.StatusBadRequest)
	assertQuery(collaborator, base, firstItem, secondItem)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT test_panorama_membership_rollback
		CHECK (event_type <> 'space.panorama_view_updated') NOT VALID`)
	must(t, err)
	if _, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, change); err == nil {
		t.Fatal("fixed membership was allowed to commit without its event")
	}
	assertQuery(collaborator, base, firstItem, secondItem)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT test_panorama_membership_rollback`)
	must(t, err)
	updated, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, change)
	must(t, err)
	if updated.Revision == collaboratorView.Revision || updated.Records != nil || !updated.CanEdit || updated.CanDelete {
		t.Fatalf("incorrect membership update response: %+v", updated)
	}
	_, err = queryPanoramaView(repo, ctx, reader, view.ID, operation)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, change)
	requireStatus(t, err, http.StatusConflict)
	change.Revision = updated.Revision
	unchanged, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, change)
	must(t, err)
	if unchanged.Revision != updated.Revision {
		t.Fatalf("equivalent update advanced fixed membership revision: %+v", unchanged)
	}
	assertQuery(collaborator, base, secondItem, replacement)
	assertQuery(reader, panoramafixture.ViewQueryInput{Search: "not selected"})

	_, err = readWorkItemRecord(repo, ctx, owner, second.ID, secondItem.RecordID)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, owner, second.ID, secondItem.RecordID, lifecycleFixtureRevision(t, repo, owner, second.ID, secondItem.RecordID), true)
	must(t, err)
	assertQuery(reader, base, replacement)
	ownerAfterArchive, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), view.ID)
	must(t, err)
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewMembershipInput{
		Revision: ownerAfterArchive.Revision, AddRecords: []store.PanoramaViewRecordRef{secondItem},
	})
	requireStatus(t, err, http.StatusBadRequest)
	_, err = setWorkItemArchived(repo, ctx, owner, second.ID, secondItem.RecordID, lifecycleFixtureRevision(t, repo, owner, second.ID, secondItem.RecordID), false)
	must(t, err)
	assertQuery(reader, base, secondItem, replacement)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), second.ID, reader.MemberID))
	assertQuery(reader, base)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), second.ID, reader.MemberID, "viewer")
	must(t, err)
	assertQuery(reader, base, secondItem, replacement)

	current, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), view.ID)
	must(t, err)
	reducedSources := []store.PanoramaViewSource{settings.Sources[0], settings.Sources[2]}
	reducedColumns := []store.PanoramaViewColumn{{ID: "severity", Name: "紧急程度", Mappings: settings.Columns[0].Mappings[:1]}}
	replacementSettings := store.PanoramaViewEditInput{Revision: current.Revision, Sources: &reducedSources, Columns: &reducedColumns}
	pruned, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(owner), view.ID, replacementSettings)
	must(t, err)
	assertQuery(owner, base, privateRef)
	replacementSettings.Revision = pruned.Revision
	replacementSettings.Sources, replacementSettings.Columns = &settings.Sources, &settings.Columns
	_, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(owner), view.ID, replacementSettings)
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
	empty, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), emptySettings)
	must(t, err)
	for _, input := range []panoramafixture.ViewQueryInput{base, {Filter: &panoramafixture.RecordQueryFilter{FieldID: "severity", Operator: "is_empty"}}} {
		page, err := queryPanoramaView(repo, ctx, owner, empty.ID, input)
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("fixed view without selected items returned candidates: %+v", page)
		}
	}
	_, err = queryPanoramaView(repo, ctx, reader, empty.ID, base)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(owner), empty.ID, store.PanoramaViewMembershipInput{
		Revision: empty.Revision, AddRecords: []store.PanoramaViewRecordRef{firstItem},
	})
	must(t, err)
	guardedSettings := settings
	guardedSettings.Name, guardedSettings.Records = "另一来源有独立默认查询", nil
	guardedSettings.Sources = settings.Sources[:2]
	guardedSettings.Columns = []store.PanoramaViewColumn{{ID: "second-severity", Name: "第二项目的紧急程度", Mappings: settings.Columns[0].Mappings[1:]}}
	guardedSettings.DefaultOperations = &store.PanoramaViewOperations{SortColumnID: "second-severity"}
	guarded, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), guardedSettings)
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), second.ID, collaborator.MemberID))
	collaboratorGuarded, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(collaborator), guarded.ID)
	must(t, err)
	projected, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), guarded.ID, store.PanoramaViewMembershipInput{
		Revision: collaboratorGuarded.Revision, AddRecords: []store.PanoramaViewRecordRef{firstItem},
	})
	must(t, err)
	if projected.Revision == collaboratorGuarded.Revision || len(projected.Sources) != 1 ||
		projected.Sources[0].ProjectID != first.ID || len(projected.Columns) != 0 || projected.DefaultOperations != nil {
		t.Fatalf("membership response exposed unavailable source configuration: %+v", projected)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), second.ID, collaborator.MemberID, "viewer")
	must(t, err)

	t.Run("waiting membership edit rechecks collaborator grant", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		current, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(collaborator), view.ID)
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
			_, err := viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(collaborator), view.ID, store.PanoramaViewMembershipInput{
				Revision: current.Revision, AddRecords: []store.PanoramaViewRecordRef{firstItem},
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
			requireStatus(t, err, http.StatusForbidden)
		case <-ctx.Done():
			t.Fatal("membership update never returned after the revocation")
		}
		after, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(collaborator), view.ID)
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
