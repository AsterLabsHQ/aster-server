package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestPanoramaViewSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	home, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "全景主页")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), home.ID, viewer.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), home.ID, editor.MemberID, "admin")
	must(t, err)
	first := createLinkTestProject(t, repo, owner, "可读来源")
	secondSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "受限来源空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	secondRelease := publishDefinitionFixture(t, repo, owner, secondSpace.ID, draft)
	second, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "受限来源", SpaceID: secondSpace.ID}, secondRelease.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, viewer} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), first.ID, actor.MemberID, "viewer")
		must(t, err)
	}

	input := store.PanoramaViewInput{Name: "  全部待交付项  ", SpaceID: home.ID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "requirement"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &store.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}},
			{ProjectID: first.ID, TypeID: "private-case"},
		},
		Columns: []store.PanoramaViewColumn{{ID: "urgency", Name: "紧急程度", Mappings: []store.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
			{ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
		}}},
	}
	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(viewer), input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(editor), input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_source")
	invalid := input
	invalid.Sources = append([]store.PanoramaViewSource{}, input.Sources...)
	invalid.Sources[1].Filter = &store.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}
	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_source")
	invalid = input
	invalid.Columns = []store.PanoramaViewColumn{{ID: "mismatch", Name: "不同类型", Mappings: []store.PanoramaViewColumnMapping{
		{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
		{ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
	}}}
	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")

	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), input)
	must(t, err)
	if view.Name != "全部待交付项" || view.Sort != "created_desc" || !store.ValidPanoramaSettingsRevision(view.Revision) || !view.CanEdit {
		t.Fatalf("unexpected created view: %+v", view)
	}
	var canonical string
	must(t, db.QueryRowContext(ctx, `SELECT settings->'columnKinds'->>'urgency' FROM panorama_views WHERE tenant_id = $1 AND id = $2`,
		owner.TenantID, view.ID).Scan(&canonical))
	if canonical != "select" {
		t.Fatalf("column shape was not pinned: %q", canonical)
	}
	unchanged, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(owner), view.ID, store.PanoramaViewEditInput{Revision: view.Revision})
	must(t, err)
	if unchanged.Revision != view.Revision {
		t.Fatalf("no-op update advanced the revision: %+v", unchanged)
	}

	list, err := viewsServiceForTest(repo).PanoramaViews(ctx, viewsActorForTest(viewer))
	must(t, err)
	if len(list) != 1 || list[0].CanEdit || len(list[0].Sources) != 0 ||
		len(list[0].Columns) != 1 || len(list[0].Columns[0].Mappings) != 0 {
		t.Fatalf("shared list disclosed authoring configuration: %+v", list)
	}
	visible, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(viewer), view.ID)
	must(t, err)
	if visible.CanEdit || len(visible.Sources) != 0 || len(visible.Columns) != 1 || len(visible.Columns[0].Mappings) != 0 {
		t.Fatalf("shared detail disclosed authoring configuration: %+v", visible)
	}
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(store.Principal{TenantID: "elsewhere", MemberID: viewer.MemberID}), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(store.Principal{TenantID: owner.TenantID, AppID: "integration-app"}), view.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	editable, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(editor), view.ID)
	must(t, err)
	if !editable.CanEdit || len(editable.Sources) != 1 ||
		editable.Sources[0].ProjectID != first.ID || len(editable.Columns[0].Mappings) != 1 ||
		editable.Columns[0].Mappings[0].ProjectID != first.ID {
		t.Fatalf("shared editor saw an inaccessible source: %+v", editable)
	}
	newName := "更新可读配置"
	edit := store.PanoramaViewEditInput{Revision: editable.Revision, Name: &newName, Sources: &editable.Sources, Columns: &editable.Columns}
	saved, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(editor), editable.ID, edit)
	must(t, err)
	if saved.Revision == editable.Revision || saved.Name != newName || len(saved.Sources) != 1 {
		t.Fatalf("scoped edit returned unexpected authoring settings: %+v", saved)
	}
	full, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), view.ID)
	must(t, err)
	if full.Name != newName || len(full.Sources) != 3 || len(full.Columns) != 1 || len(full.Columns[0].Mappings) != 2 {
		t.Fatalf("scoped edit failed to preserve the owner's settings: %+v", full)
	}
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(editor), view.ID, editable.Revision), http.StatusConflict, "stale_panorama_view_revision")
	viewerCurrent, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(viewer), view.ID)
	must(t, err)
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(viewer), view.ID, viewerCurrent.Revision), http.StatusForbidden, "space_admin_required")
	must(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(editor), view.ID, saved.Revision))
	private, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(viewer), store.PanoramaViewInput{
		Name: "我的来源", SpaceID: home.ID, Visibility: "private", Sources: []store.PanoramaViewSource{{ProjectID: first.ID, TypeID: "requirement"}},
	})
	must(t, err)
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), private.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	must(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(viewer), private.ID, private.Revision))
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
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "全景来源权限组", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	home, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "全景主页")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), home.ID, editor.MemberID, "admin")
	must(t, err)
	first := createLinkTestProject(t, repo, owner, "保留的来源")
	secondSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "待移除来源空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].ReadGroupIDs = []string{group.ID}
	release := publishDefinitionFixture(t, repo, owner, secondSpace.ID, draft)
	second, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "待移除的来源", SpaceID: secondSpace.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), first.ID, editor.MemberID, "viewer")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), store.PanoramaViewInput{
		Name: "两个来源", SpaceID: home.ID, Visibility: "shared", Sources: []store.PanoramaViewSource{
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
			_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), second.ID, editor.MemberID, "viewer")
			must(t, err)
			visible, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(editor), view.ID)
			must(t, err)
			if len(visible.Sources) != 2 {
				t.Fatalf("editor could not access both sources before revocation: %+v", visible)
			}
			name, sources := "仅保留第一个来源", visible.Sources[:1]
			input := store.PanoramaViewEditInput{Revision: visible.Revision, Name: &name, Sources: &sources}

			revocation, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer revocation.Rollback()
			var blocker int
			must(t, revocation.QueryRowContext(ctx, test.lock, owner.TenantID, test.id).Scan(&blocker))
			_, err = revocation.ExecContext(ctx, test.revoke, owner.TenantID, test.id, editor.MemberID)
			must(t, err)
			result := make(chan error, 1)
			go func() {
				_, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(editor), view.ID, input)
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
			current, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), view.ID)
			must(t, err)
			if current.Name != view.Name || current.Revision != view.Revision || len(current.Sources) != 2 {
				t.Fatalf("rejected update changed the view: %+v", current)
			}
		})
	}
}
