package store_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestMetricBoardLifecycleAndAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	collaborator := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "度量看板空间")
	must(t, err)
	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "度量看板另一空间")
	must(t, err)
	for _, member := range []store.Principal{collaborator, reader} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
		must(t, err)
	}
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "度量看板项目", SpaceID: space.ID})
	must(t, err)
	for _, member := range []store.Principal{collaborator, reader} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "看板协作者组", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	spaceScope := store.MetricBoardScope{SpaceID: space.ID}
	projectScope := store.MetricBoardScope{ProjectID: project.ID}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	access := store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}},
		GroupGrants: []store.ViewAccessGroupGrant{{GroupID: group.ID, Role: "collaborator"}}}
	input := store.MetricBoardInput{Name: "空间限制看板", Access: &access, Filters: store.MetricBoardFilters{CreatedFrom: &start}}
	_, err = viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(collaborator), spaceScope, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), spaceScope, input)
	must(t, err)
	if !store.ValidMetricBoardID(board.ID) || board.MetricBoardScope != spaceScope || board.Revision != 1 || !board.CanEdit || !board.CanDelete || !board.CanManageAccess {
		t.Fatalf("invalid space board creation: %+v", board)
	}
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(outsider), board.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")
	visible, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(reader), board.ID)
	must(t, err)
	projection, err := json.Marshal(visible)
	must(t, err)
	if visible.CanEdit || visible.CanDelete || visible.CanManageAccess || strings.Contains(string(projection), `"filters"`) {
		t.Fatalf("reader inherited board management or raw filters: %s", projection)
	}
	editable, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(collaborator), board.ID)
	must(t, err)
	if !editable.CanEdit || editable.CanDelete || editable.CanManageAccess || editable.Filters.CreatedFrom == nil || !editable.Filters.CreatedFrom.Equal(start) {
		t.Fatalf("live group collaborator missed filters or capability: %+v", editable)
	}
	_, err = viewsServiceForTest(repo).MetricBoardAccess(ctx, viewsActorForTest(collaborator), board.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	settings, err := viewsServiceForTest(repo).MetricBoardAccess(ctx, viewsActorForTest(admin), board.ID)
	must(t, err)
	if len(settings.Grants) != 1 || len(settings.GroupGrants) != 1 || settings.GroupGrants[0].GroupID != group.ID {
		t.Fatalf("invalid board access settings: %+v", settings)
	}
	input.Name, input.Revision, input.Access = "协作者更新后的看板", board.Revision, nil
	updated, err := viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(collaborator), board.ID, input)
	must(t, err)
	if updated.Revision != board.Revision+1 || updated.Name != input.Name {
		t.Fatalf("group collaborator could not update the board: %+v", updated)
	}
	requireDomainError(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(collaborator), board.ID, updated.Revision), http.StatusForbidden, "space_admin_required")
	_, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: false, Revision: group.Revision, MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	input.Revision = updated.Revision
	_, err = viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(collaborator), board.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")
	changed, err := viewsServiceForTest(repo).UpdateMetricBoardAccess(ctx, viewsActorForTest(admin), board.ID, store.ViewAccessInput{
		Revision: updated.Revision, ViewAccessSettings: store.ViewAccessSettings{Mode: "space", Grants: access.Grants},
	})
	must(t, err)
	if changed.Revision != updated.Revision+1 || len(changed.GroupGrants) != 1 {
		t.Fatalf("board access revision or retained group changed unexpectedly: %+v", changed)
	}
	_, err = viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(collaborator), board.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = viewsServiceForTest(repo).MetricBoardRecycleBin(ctx, viewsActorForTest(reader), spaceScope, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")

	projectBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), projectScope, store.MetricBoardInput{Name: "项目范围看板"})
	must(t, err)
	if projectBoard.ProjectID != project.ID || projectBoard.SpaceID != space.ID || projectBoard.AccessMode != "project" {
		t.Fatalf("project board lost its home space or grant mode: %+v", projectBoard)
	}
	_, err = db.ExecContext(ctx, `UPDATE metric_boards SET space_id=$3 WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, projectBoard.ID, otherSpace.ID)
	var violation *pgconn.PgError
	if !errors.As(err, &violation) || violation.Code != "23503" {
		t.Fatalf("expected project and space ownership FK rejection: %v", err)
	}
	spaceBoards, err := viewsServiceForTest(repo).MetricBoards(ctx, viewsActorForTest(admin), spaceScope)
	must(t, err)
	if len(spaceBoards) != 1 || spaceBoards[0].ID != board.ID {
		t.Fatalf("space scope included project board: %+v", spaceBoards)
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "只读看板应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	appBoards, err := viewsServiceForTest(repo).MetricBoards(ctx, viewsActorForTest(app), projectScope)
	must(t, err)
	if len(appBoards) != 1 || appBoards[0].ID != projectBoard.ID || appBoards[0].CanEdit {
		t.Fatalf("application board visibility did not stay in its project: %+v", appBoards)
	}
	limitedScopes := []string{store.ApplicationScopeProjectsRead}
	limitedCredential := installLinkTestApplication(t, repo, admin, project, "仅有项目读取权限的应用", "viewer", limitedScopes)
	limitedApp := issueEventTestPrincipal(t, repo, limitedCredential, limitedScopes)
	for _, id := range []string{projectBoard.ID, board.ID, "00000000-0000-7000-8000-0000000000ed"} {
		_, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(limitedApp), id)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
		_, err = viewsServiceForTest(repo).MetricBoardCharts(ctx, viewsActorForTest(limitedApp), id)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(app), board.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")

	_, err = viewsServiceForTest(repo).MetricBoards(ctx, viewsActorForTest(app), spaceScope)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	mixed := app
	mixed.MemberID = admin.MemberID
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(mixed), projectBoard.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = viewsServiceForTest(repo).MetricBoards(ctx, viewsActorForTest(mixed), projectScope)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	projectAccess, err := viewsServiceForTest(repo).UpdateMetricBoardAccess(ctx, viewsActorForTest(admin), projectBoard.ID, store.ViewAccessInput{
		Revision: projectBoard.Revision, ViewAccessSettings: store.ViewAccessSettings{
			Mode: "project", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "collaborator"}},
		},
	})
	must(t, err)
	granted, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(reader), projectBoard.ID)
	must(t, err)
	if !granted.CanEdit {
		t.Fatalf("explicit project board collaborator could not edit: %+v", granted)
	}
	_, err = db.ExecContext(ctx, `UPDATE metric_board_member_grants SET project_id=NULL
		WHERE (tenant_id,board_id,member_id)=($1,$2,$3)`, admin.TenantID, projectBoard.ID, reader.MemberID)
	if !errors.As(err, &violation) || violation.Code != "23503" || violation.ConstraintName != "metric_board_member_grants_board_scope_fk" {
		t.Fatalf("project grant bypassed its board owner scope check: %v", err)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID))
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(reader), projectBoard.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")
	spaceAccessAfterRemoval, err := viewsServiceForTest(repo).MetricBoardAccess(ctx, viewsActorForTest(admin), board.ID)
	must(t, err)
	if len(spaceAccessAfterRemoval.Grants) != 1 || spaceAccessAfterRemoval.Grants[0].MemberID != reader.MemberID {
		t.Fatalf("project membership removal cleared a separate space board grant: %+v", spaceAccessAfterRemoval)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	nowViewer, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(reader), projectBoard.ID)
	must(t, err)
	remaining, err := viewsServiceForTest(repo).MetricBoardAccess(ctx, viewsActorForTest(admin), projectBoard.ID)
	must(t, err)
	if nowViewer.CanEdit || len(remaining.Grants) != 0 {
		t.Fatalf("rejoining the project restored an explicit chart board grant: %+v / %+v", nowViewer, remaining)
	}
	_, err = viewsServiceForTest(repo).UpdateMetricBoardAccess(ctx, viewsActorForTest(admin), projectBoard.ID, store.ViewAccessInput{
		Revision: projectAccess.Revision, ViewAccessSettings: store.ViewAccessSettings{Mode: "restricted"},
	})
	must(t, err)
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(app), projectBoard.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")

	requireDomainError(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, updated.Revision), http.StatusConflict, "stale_metric_board_revision")
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_board_delete CHECK (event_type <> 'space.metric_board_deleted') NOT VALID`)
	must(t, err)
	if err := viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, changed.Revision); err == nil || !strings.Contains(err.Error(), "reject_board_delete") {
		t.Fatalf("board delete did not share its outbox transaction: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_board_delete`)
	must(t, err)
	must(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, changed.Revision))
	_, err = viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(admin), board.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")
	bin, err := viewsServiceForTest(repo).MetricBoardRecycleBin(ctx, viewsActorForTest(admin), spaceScope, store.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != board.ID || bin.Items[0].DeletedAt == nil || bin.Items[0].DeletedByMemberID != admin.MemberID {
		t.Fatalf("board deletion receipt missing from recycle bin: %+v", bin)
	}
	_, err = viewsServiceForTest(repo).RestoreMetricBoardFromRecycleBin(ctx, viewsActorForTest(admin), board.ID, changed.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_board_revision")
	restored, err := viewsServiceForTest(repo).RestoreMetricBoardFromRecycleBin(ctx, viewsActorForTest(admin), board.ID, bin.Items[0].Revision)
	must(t, err)
	if restored.Revision != changed.Revision+2 || restored.DeletedAt == nil || !restored.DeletedAt.Equal(*bin.Items[0].DeletedAt) {
		t.Fatalf("invalid board restoration receipt: %+v", restored)
	}
	restoredBoard, err := viewsServiceForTest(repo).MetricBoard(ctx, viewsActorForTest(admin), board.ID)
	must(t, err)
	if restoredBoard.AccessMode != "space" || restoredBoard.Filters.CreatedFrom == nil || !restoredBoard.Filters.CreatedFrom.Equal(start) {
		t.Fatalf("board restoration lost access or filters: %+v", restoredBoard)
	}
	spaceAudit, err := definitionServiceForTest(repo).SpaceAudit(ctx, definitionActorForTest(admin), space.ID, store.SpaceAuditQuery{EventType: "space.metric_board_restored"})
	must(t, err)
	if len(spaceAudit.Items) != 1 {
		t.Fatalf("board restoration absent from space audit: %+v", spaceAudit)
	}
	spaceDetails, err := definitionServiceForTest(repo).SpaceAuditEvent(ctx, definitionActorForTest(admin), space.ID, spaceAudit.Items[0].ID)
	must(t, err)
	if len(spaceDetails.Details) != 2 || spaceDetails.Details["boardId"] != board.ID || spaceDetails.Details["revision"] != restored.Revision {
		t.Fatalf("invalid safe space audit details: %+v", spaceDetails)
	}
	projectAudit, err := definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "project.metric_board_created"})
	must(t, err)
	if len(projectAudit.Items) != 1 || projectAudit.Items[0].Resource.ID != projectBoard.ID {
		t.Fatalf("project board missing from configuration audit: %+v", projectAudit)
	}
}
