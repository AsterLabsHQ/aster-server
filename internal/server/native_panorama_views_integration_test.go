package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaViewSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "全景主页")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, viewer.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, editor.MemberID, "admin")
	must(t, err)
	first := viewFixtureLinkProject(t, repo, owner, "可读来源")
	secondSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "受限来源空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	secondRelease := publishViewFixtureTemplate(t, repo, owner, secondSpace.ID, draft)
	second, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "受限来源", SpaceID: secondSpace.ID}, secondRelease)
	must(t, err)
	for _, actor := range []testworld.Actor{editor, viewer} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), first.ID, actor.MemberID, "viewer")
		must(t, err)
	}

	input := viewsmodel.PanoramaViewInput{Name: "  全部待交付项  ", SpaceID: home.ID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "requirement"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}},
			{ProjectID: first.ID, TypeID: "private-case"},
		},
		Columns: []viewsmodel.PanoramaViewColumn{{ID: "urgency", Name: "紧急程度", Mappings: []viewsmodel.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
			{ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
		}}},
	}
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, viewer), input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, editor), input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_source")
	invalid := input
	invalid.Sources = append([]viewsmodel.PanoramaViewSource{}, input.Sources...)
	invalid.Sources[1].Filter = &viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_source")
	invalid = input
	invalid.Columns = []viewsmodel.PanoramaViewColumn{{ID: "mismatch", Name: "不同类型", Mappings: []viewsmodel.PanoramaViewColumnMapping{
		{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
		{ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
	}}}
	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")

	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), input)
	must(t, err)
	if view.Name != "全部待交付项" || view.Sort != "created_desc" || !viewsmodel.ValidPanoramaSettingsRevision(view.Revision) || !view.CanEdit {
		t.Fatalf("unexpected created view: %+v", view)
	}
	var canonical string
	must(t, db.QueryRowContext(ctx, `SELECT settings->'columnKinds'->>'urgency' FROM panorama_views WHERE tenant_id = $1 AND id = $2`,
		owner.TenantID, view.ID).Scan(&canonical))
	if canonical != "select" {
		t.Fatalf("column shape was not pinned: %q", canonical)
	}
	unchanged, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.PanoramaViewEditInput{Revision: view.Revision})
	must(t, err)
	if unchanged.Revision != view.Revision {
		t.Fatalf("no-op update advanced the revision: %+v", unchanged)
	}

	list, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, viewer))
	must(t, err)
	if len(list) != 1 || list[0].CanEdit || len(list[0].Sources) != 0 ||
		len(list[0].Columns) != 1 || len(list[0].Columns[0].Mappings) != 0 {
		t.Fatalf("shared list disclosed authoring configuration: %+v", list)
	}
	visible, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, viewer), view.ID)
	must(t, err)
	if visible.CanEdit || len(visible.Sources) != 0 || len(visible.Columns) != 1 || len(visible.Columns[0].Mappings) != 0 {
		t.Fatalf("shared detail disclosed authoring configuration: %+v", visible)
	}
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, testworld.Actor{TenantID: "elsewhere", MemberID: viewer.MemberID}), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, testworld.Actor{TenantID: owner.TenantID, AppID: "integration-app"}), view.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	editable, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, editor), view.ID)
	must(t, err)
	if !editable.CanEdit || len(editable.Sources) != 1 ||
		editable.Sources[0].ProjectID != first.ID || len(editable.Columns[0].Mappings) != 1 ||
		editable.Columns[0].Mappings[0].ProjectID != first.ID {
		t.Fatalf("shared editor saw an inaccessible source: %+v", editable)
	}
	newName := "更新可读配置"
	edit := viewsmodel.PanoramaViewEditInput{Revision: editable.Revision, Name: &newName, Sources: &editable.Sources, Columns: &editable.Columns}
	saved, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, editor), editable.ID, edit)
	must(t, err)
	if saved.Revision == editable.Revision || saved.Name != newName || len(saved.Sources) != 1 {
		t.Fatalf("scoped edit returned unexpected authoring settings: %+v", saved)
	}
	full, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
	must(t, err)
	if full.Name != newName || len(full.Sources) != 3 || len(full.Columns) != 1 || len(full.Columns[0].Mappings) != 2 {
		t.Fatalf("scoped edit failed to preserve the owner's settings: %+v", full)
	}
	requireDomainError(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, editor), view.ID, editable.Revision), http.StatusConflict, "stale_panorama_view_revision")
	viewerCurrent, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, viewer), view.ID)
	must(t, err)
	requireDomainError(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, viewer), view.ID, viewerCurrent.Revision), http.StatusForbidden, "space_admin_required")
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, editor), view.ID, saved.Revision))
	private, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, viewer), viewsmodel.PanoramaViewInput{
		Name: "我的来源", SpaceID: home.ID, Visibility: "private", Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "requirement"}},
	})
	must(t, err)
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), private.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, viewer), private.ID, private.Revision))
	var sharedAudit, allAudit, events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE details->>'viewId' = $3), count(*),
		(SELECT count(*) FROM space_event_outbox WHERE tenant_id = $1 AND space_id = $2 AND event_type LIKE 'space.panorama_view_%')
		FROM space_audit_events WHERE tenant_id = $1 AND space_id = $2 AND event_type LIKE 'space.panorama_view_%'`,
		owner.TenantID, home.ID, view.ID).Scan(&sharedAudit, &allAudit, &events))
	if sharedAudit != 3 || allAudit != 3 || events != 3 {
		t.Fatalf("unexpected shared audit/outbox coverage: %d/%d/%d", sharedAudit, allAudit, events)
	}
}

func TestPanoramaViewOmittedSourcesSerializeRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "全景来源权限组", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "全景主页")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, editor.MemberID, "admin")
	must(t, err)
	first := viewFixtureLinkProject(t, repo, owner, "保留的来源")
	secondSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "待移除来源空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].ReadGroupIDs = []string{group.ID}
	release := publishViewFixtureTemplate(t, repo, owner, secondSpace.ID, draft)
	second, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "待移除的来源", SpaceID: secondSpace.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), first.ID, editor.MemberID, "viewer")
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{
		Name: "两个来源", SpaceID: home.ID, Visibility: "shared", Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "requirement"}, {ProjectID: second.ID, TypeID: "bug"},
		},
	})
	must(t, err)

	for _, test := range []struct{ name, id, lock, revoke string }{
		{"project membership", second.ID,
			`SELECT pg_backend_pid() FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
			`DELETE FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`},
		{"permission group membership", group.ID,
			`SELECT pg_backend_pid() FROM tenant_permission_groups WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
			`DELETE FROM tenant_permission_group_members WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, editor.MemberID, "viewer")
			must(t, err)
			visible, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, editor), view.ID)
			must(t, err)
			if len(visible.Sources) != 2 {
				t.Fatalf("editor could not access both sources before revocation: %+v", visible)
			}
			name, sources := "仅保留第一个来源", visible.Sources[:1]
			input := viewsmodel.PanoramaViewEditInput{Revision: visible.Revision, Name: &name, Sources: &sources}

			revocation, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer revocation.Rollback()
			var blocker int
			must(t, revocation.QueryRowContext(ctx, test.lock, owner.TenantID, test.id).Scan(&blocker))
			_, err = revocation.ExecContext(ctx, test.revoke, owner.TenantID, test.id, editor.MemberID)
			must(t, err)
			result := make(chan error, 1)
			go func() {
				_, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, editor), view.ID, input)
				result <- err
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
				case err := <-result:
					t.Fatalf("update completed while source access was changing: %v", err)
				case <-ctx.Done():
					t.Fatalf("update did not wait for source revocation: %v", ctx.Err())
				case <-poll.C:
				}
			}

			must(t, revocation.Commit())
			select {
			case err := <-result:
				requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
			case <-ctx.Done():
				t.Fatalf("update did not finish after source revocation: %v", ctx.Err())
			}
			current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
			must(t, err)
			if current.Name != view.Name || current.Revision != view.Revision || len(current.Sources) != 2 {
				t.Fatalf("rejected update changed the view: %+v", current)
			}
		})
	}
}
