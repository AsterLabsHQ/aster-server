package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaViewAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	collaborator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	missingHomeMembership := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "全景视图所属空间")
	must(t, err)
	for _, actor := range []testworld.Actor{collaborator, reader, outsider} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, actor.MemberID, "member")
		must(t, err)
	}
	homeGroup, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), home.ID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "全景协作组", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	readGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "全景查看组", MemberIDs: []string{reader.MemberID, missingHomeMembership.MemberID},
	})
	must(t, err)
	newSource := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		configuration := projectfixture.SampleDefinition()
		configuration.Revision = 1
		configuration.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, configuration)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project
	}
	first := newSource("第一条全景来源")
	second := newSource("第二条全景来源")
	for _, actor := range []testworld.Actor{collaborator, reader, outsider, missingHomeMembership} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), first.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), second.SpaceID, outsider.MemberID, "member")
	must(t, err)
	wrongSpace, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), second.SpaceID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "另一空间的组", MemberIDs: []string{outsider.MemberID},
	})
	must(t, err)
	createRecord := func(projectID, title string, reviewers ...string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"仅有角色权限可知"`)},
		}
		if len(reviewers) != 0 {
			input.RoleAssignments = map[string][]string{"qa": reviewers}
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, input, "")
		must(t, err)
		return item
	}
	firstRecord := createRecord(first.ID, "已授权来源甲", reader.MemberID)
	secondRecord := createRecord(first.ID, "已授权来源乙")
	createRecord(second.ID, "受限来源数据")
	access := viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "viewer"}},
		GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: homeGroup.ID, Role: "collaborator"}, {GroupID: readGroup.ID, Role: "viewer"}}}
	settings := viewsmodel.PanoramaViewInput{Name: "跨空间缺陷复盘", SpaceID: home.ID, Visibility: "shared", Access: &access,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "bug"}, {ProjectID: second.ID, TypeID: "bug"}},
		Columns: []viewsmodel.PanoramaViewColumn{{ID: "severity", Name: "紧急程度", Mappings: []viewsmodel.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "bug", FieldID: "priority"}, {ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
		}}},
	}
	invalid := settings
	invalid.Access = &viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: wrongSpace.ID, Role: "viewer"}}}
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid.Access = &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: missingHomeMembership.MemberID, Role: "viewer"}}}
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	listed, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, admin))
	must(t, err)
	if len(listed) != 0 {
		t.Fatalf("invalid grants left a panorama view: %+v", listed)
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), settings)
	must(t, err)
	if view.AccessMode != "restricted" || !view.CanEdit || !view.CanDelete || !view.CanManageAccess || view.Access != nil {
		t.Fatalf("incorrect administrator view metadata: %+v", view)
	}
	assertHidden := func(actor testworld.Actor) {
		t.Helper()
		items, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, actor))
		must(t, err)
		if slices.ContainsFunc(items, func(item viewsmodel.PanoramaView) bool { return item.ID == view.ID }) {
			t.Fatalf("restricted panorama listed for %s", actor.MemberID)
		}
		_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, actor), view.ID)
		requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
		_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, actor), view.ID, panoramafixture.ViewQueryInput{})
		requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	}
	assertHidden(outsider)
	assertHidden(missingHomeMembership)
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, testworld.Actor{TenantID: "another-tenant", MemberID: reader.MemberID}), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, testworld.Actor{TenantID: admin.TenantID, AppID: "integration-app"}), view.ID, panoramafixture.ViewQueryInput{})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	visible, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	if visible.CanEdit || visible.CanDelete || visible.CanManageAccess || len(visible.Sources) != 0 || len(visible.Columns) != 1 || len(visible.Columns[0].Mappings) != 0 {
		t.Fatalf("ordinary reader received panorama authoring details: %+v", visible)
	}
	editable, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
	must(t, err)
	if !editable.CanEdit || editable.CanDelete || editable.CanManageAccess || len(editable.Sources) != 1 ||
		editable.Sources[0].ProjectID != first.ID || len(editable.Columns) != 1 || len(editable.Columns[0].Mappings) != 1 ||
		editable.Columns[0].Mappings[0].ProjectID != first.ID {
		t.Fatalf("collaborator access escaped the caller's independent source permissions: %+v", editable)
	}
	encoded, err := json.Marshal(editable)
	must(t, err)
	if strings.Contains(string(encoded), readGroup.ID) || strings.Contains(string(encoded), homeGroup.ID) {
		t.Fatalf("view metadata exposed its grant roster: %s", encoded)
	}
	beforeACL, err := repo.Views.PanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	_, err = repo.Views.PanoramaViewAccess(ctx, viewFixtureActor(t, collaborator), view.ID)
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, collaborator), view.ID, viewsmodel.PanoramaViewAccessInput{Revision: beforeACL.Revision, ViewAccessSettings: access})
	requireViewStatus(t, err, http.StatusForbidden)
	requireViewStatus(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID, view.Revision), http.StatusForbidden)
	readOnlyEdit := viewsmodel.PanoramaViewEditInput{Revision: editable.Revision, Sources: &settings.Sources}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, reader), view.ID, readOnlyEdit)
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID, readOnlyEdit)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_source")
	page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, collaborator), view.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	ids := []string{firstRecord.ID, secondRecord.ID}
	if len(page.Items) != len(ids) {
		t.Fatalf("query returned unexpected sources: %+v", page)
	}
	for _, item := range page.Items {
		if item.Project.ID != first.ID || !slices.Contains(ids, item.Record.ID) || item.Record.CanEdit || item.Record.Values["severity"] == nil {
			t.Fatalf("query elevated source row permissions or lost the public field: %+v", item)
		}
	}
	protected, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "含角色字段的复盘视图", SpaceID: home.ID, Visibility: "shared", Access: &access, Sources: settings.Sources[:1],
		Columns: []viewsmodel.PanoramaViewColumn{{ID: "note", Name: "复盘备注", Mappings: []viewsmodel.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "bug", FieldID: "evidence"},
		}}},
	})
	must(t, err)
	for _, actor := range []testworld.Actor{reader, collaborator} {
		page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, actor), protected.ID, panoramafixture.ViewQueryInput{})
		must(t, err)
		if len(page.Items) != len(ids) {
			t.Fatalf("field permission changed work item visibility for %s: %+v", actor.MemberID, page)
		}
		seen := make(map[string]bool, len(ids))
		for _, item := range page.Items {
			if !slices.Contains(ids, item.Record.ID) || seen[item.Record.ID] {
				t.Fatalf("field projection returned an unexpected or repeated row for %s: %+v", actor.MemberID, page)
			}
			seen[item.Record.ID] = true
			shouldSeeField := actor.MemberID == reader.MemberID && item.Record.ID == firstRecord.ID
			value := item.Record.Values["note"]
			if shouldSeeField && string(value) != `"仅有角色权限可知"` || !shouldSeeField && value != nil {
				t.Fatalf("query returned incorrect field projection for %s: %+v", actor.MemberID, item)
			}
		}
	}
	firstPage, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Limit: 1})
	must(t, err)
	if firstPage.NextCursor == "" {
		t.Fatal("expected a resumable panorama view query")
	}
	editable.Name = "全景协作者编排"
	updated, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, collaborator), editable.ID, viewsmodel.PanoramaViewEditInput{Revision: editable.Revision, Name: &editable.Name})
	must(t, err)
	if !updated.CanEdit || updated.CanDelete || updated.CanManageAccess || updated.Name != editable.Name || updated.Revision == editable.Revision {
		t.Fatalf("group role could not rename the view: %+v", updated)
	}
	ownerSettings, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	if len(ownerSettings.Sources) != len(settings.Sources) {
		t.Fatalf("collaborator edit removed a concealed source: %+v", ownerSettings.Sources)
	}
	continued, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Limit: 1, Cursor: firstPage.NextCursor})
	must(t, err)
	if continued.ViewRevision != firstPage.ViewRevision || len(continued.Items) != 1 {
		t.Fatalf("a rename changed the reader's query state: %+v", continued)
	}
	firstPage, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Limit: 1})
	must(t, err)
	if firstPage.NextCursor == "" {
		t.Fatal("expected a resumable query before the access-only change")
	}
	changedPolicy := viewsmodel.PanoramaViewAccessInput{Revision: beforeACL.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}}}
	policy, err := repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID, changedPolicy)
	must(t, err)
	if len(policy.Grants) != 0 || len(policy.GroupGrants) != 2 || policy.Revision == beforeACL.Revision {
		t.Fatalf("omitting groupGrants in an old client lost group policy: %+v", policy)
	}
	continued, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Limit: 1, Cursor: firstPage.NextCursor})
	must(t, err)
	if continued.ViewRevision != firstPage.ViewRevision || len(continued.Items) != 1 {
		t.Fatalf("an unrelated ACL edit changed the reader's query state: %+v", continued)
	}
	policyNoOp, err := repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.PanoramaViewAccessInput{Revision: policy.Revision, ViewAccessSettings: policy.ViewAccessSettings})
	must(t, err)
	if policyNoOp.Revision != policy.Revision {
		t.Fatalf("identical policy advanced the view revision: %+v", policyNoOp)
	}
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, reader.MemberID))
	assertHidden(reader)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, reader.MemberID, "member")
	must(t, err)
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)

	t.Run("waiting editor loses permission when group removal commits", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		revocation, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer revocation.Rollback()
		var blocker int
		must(t, revocation.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_permission_groups WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, homeGroup.ID).Scan(&blocker))
		_, err = revocation.ExecContext(ctx, `DELETE FROM tenant_permission_group_members WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`,
			admin.TenantID, homeGroup.ID, collaborator.MemberID)
		must(t, err)
		current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID)
		must(t, err)
		current.Name = "并发撤权后拒绝更新"
		done := make(chan error, 1)
		go func() {
			_, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, collaborator), view.ID, viewsmodel.PanoramaViewEditInput{Revision: current.Revision, Name: &current.Name})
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
				t.Fatalf("panorama update completed before waiting for revocation: %v", err)
			case <-ctx.Done():
				t.Fatal("panorama update never reached the group lock")
			case <-poll.C:
			}
		}
		must(t, revocation.Commit())
		select {
		case err := <-done:
			requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
		case <-ctx.Done():
			t.Fatal("panorama update did not finish after revocation")
		}
		stored, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
		must(t, err)
		if stored.Name != editable.Name || stored.Revision != ownerSettings.Revision {
			t.Fatalf("revoked update changed the persisted view: %+v", stored)
		}
	})
	assertHidden(collaborator)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, readGroup.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: readGroup.Name, Revision: readGroup.Revision, Active: false, MemberIDs: readGroup.MemberIDs,
	})
	must(t, err)
	assertHidden(reader)
	clear := viewsmodel.PanoramaViewAccessInput{
		Revision: policy.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "space", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{}},
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT test_panorama_acl_rollback
		CHECK (event_type <> 'space.panorama_view_updated') NOT VALID`)
	must(t, err)
	if _, err := repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID, clear); err == nil {
		t.Fatal("panorama access policy committed despite the failed outbox write")
	}
	assertHidden(outsider)
	retained, err := repo.Views.PanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	if retained.Mode != "restricted" || retained.Revision != policy.Revision || !slices.Equal(retained.GroupGrants, policy.GroupGrants) {
		t.Fatalf("failed event partially applied access policy: %+v", retained)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT test_panorama_acl_rollback`)
	must(t, err)
	cleared, err := repo.Views.UpdatePanoramaViewAccess(ctx, viewFixtureActor(t, admin), view.ID, clear)
	must(t, err)
	if cleared.Mode != "space" || len(cleared.GroupGrants) != 0 || cleared.Revision == policy.Revision {
		t.Fatalf("explicit empty group policy did not clear existing grants: %+v", cleared)
	}
	visible, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, outsider), view.ID)
	must(t, err)
	if visible.CanEdit || visible.CanManageAccess || visible.AccessMode != "space" {
		t.Fatalf("space-wide mode did not restore ordinary reader access: %+v", visible)
	}
	assertMinimalPanoramaViewEvents(t, db, admin.TenantID, home.ID, view.ID, 4)
	direct, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "仅人员直接授权", SpaceID: home.ID, Visibility: "shared", Sources: settings.Sources[:1],
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "collaborator"}}},
	})
	must(t, err)
	direct, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), direct.ID)
	must(t, err)
	direct.Name = "直接授权成员保存配置"
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, collaborator), direct.ID, viewsmodel.PanoramaViewEditInput{Revision: direct.Revision, Name: &direct.Name})
	must(t, err)
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, collaborator.MemberID))
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), direct.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, collaborator.MemberID, "member")
	must(t, err)
	reactivated, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, collaborator), direct.ID)
	must(t, err)
	if !reactivated.CanEdit || reactivated.CanDelete || reactivated.CanManageAccess {
		t.Fatalf("retained direct grant did not resume with home space access: %+v", reactivated)
	}
}

func assertMinimalPanoramaViewEvents(t *testing.T, db *sql.DB, tenantID, spaceID, viewID string, want int) {
	t.Helper()
	var published, audited, unexpected int
	must(t, db.QueryRowContext(t.Context(), `SELECT count(*), count(a.id), count(*) FILTER (WHERE
		o.payload->'resource' IS DISTINCT FROM jsonb_build_object('type', 'panorama_view', 'id', $3::text)
		OR o.payload->'data' IS DISTINCT FROM jsonb_build_object('viewId', $3::text)
		OR o.payload->>'event_id' IS DISTINCT FROM o.event_id
		OR o.payload->>'type' IS DISTINCT FROM o.event_type
		OR a.event_type IS DISTINCT FROM o.event_type
		OR a.actor_member_id IS DISTINCT FROM o.payload #>> '{actor,memberId}'
		OR a.occurred_at IS DISTINCT FROM o.occurred_at
		OR a.resource_type IS DISTINCT FROM 'panorama_view'
		OR a.resource_id IS DISTINCT FROM $3::text
		OR a.resource_revision IS NOT NULL
		OR a.details IS DISTINCT FROM o.payload->'data')
		FROM space_event_outbox o
		LEFT JOIN space_audit_events a
			ON (a.tenant_id, a.space_id, a.id) = (o.tenant_id, o.space_id, o.event_id)
		WHERE (o.tenant_id, o.space_id) = ($1, $2) AND o.payload #>> '{resource,id}' = $3`,
		tenantID, spaceID, viewID).Scan(&published, &audited, &unexpected))
	if published != want || audited != want || unexpected != 0 {
		t.Fatalf("want %d correlated minimal panorama events, got published=%d audited=%d unexpected=%d",
			want, published, audited, unexpected)
	}
}
