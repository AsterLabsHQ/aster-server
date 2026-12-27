package server_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMetricBoardLifecycleAndAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	collaborator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "度量看板空间")
	must(t, err)
	otherSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "度量看板另一空间")
	must(t, err)
	for _, member := range []testworld.Actor{collaborator, reader} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member.MemberID, "member")
		must(t, err)
	}
	project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "度量看板项目", SpaceID: space.ID})
	must(t, err)
	for _, member := range []testworld.Actor{collaborator, reader} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "看板协作者组", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	spaceScope := viewsmodel.MetricBoardScope{SpaceID: space.ID}
	projectScope := viewsmodel.MetricBoardScope{ProjectID: project.ID}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	access := viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}},
		GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: group.ID, Role: "collaborator"}}}
	input := viewsmodel.MetricBoardInput{Name: "空间限制看板", Access: &access, Filters: viewsmodel.MetricBoardFilters{CreatedFrom: &start}}
	_, err = repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, collaborator), spaceScope, input)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "space_admin_required")
	board, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), spaceScope, input)
	must(t, err)
	if !viewsmodel.ValidMetricBoardID(board.ID) || board.MetricBoardScope != spaceScope || board.Revision != 1 || !board.CanEdit || !board.CanDelete || !board.CanManageAccess {
		t.Fatalf("invalid space board creation: %+v", board)
	}
	_, err = repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, outsider), board.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")
	visible, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, reader), board.ID)
	must(t, err)
	projection, err := json.Marshal(visible)
	must(t, err)
	if visible.CanEdit || visible.CanDelete || visible.CanManageAccess || strings.Contains(string(projection), `"filters"`) {
		t.Fatalf("reader inherited board management or raw filters: %s", projection)
	}
	editable, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, collaborator), board.ID)
	must(t, err)
	if !editable.CanEdit || editable.CanDelete || editable.CanManageAccess || editable.Filters.CreatedFrom == nil || !editable.Filters.CreatedFrom.Equal(start) {
		t.Fatalf("live group collaborator missed filters or capability: %+v", editable)
	}
	_, err = repo.Views.MetricBoardAccess(ctx, viewsActorForAPITest(t, collaborator), board.ID)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "space_admin_required")
	settings, err := repo.Views.MetricBoardAccess(ctx, viewsActorForAPITest(t, admin), board.ID)
	must(t, err)
	if len(settings.Grants) != 1 || len(settings.GroupGrants) != 1 || settings.GroupGrants[0].GroupID != group.ID {
		t.Fatalf("invalid board access settings: %+v", settings)
	}
	input.Name, input.Revision, input.Access = "协作者更新后的看板", board.Revision, nil
	updated, err := repo.Views.UpdateMetricBoard(ctx, viewsActorForAPITest(t, collaborator), board.ID, input)
	must(t, err)
	if updated.Revision != board.Revision+1 || updated.Name != input.Name {
		t.Fatalf("group collaborator could not update the board: %+v", updated)
	}
	requireMetricSnapshotError(t, repo.Views.DeleteMetricBoard(ctx, viewsActorForAPITest(t, collaborator), board.ID, updated.Revision), http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: false, Revision: group.Revision, MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	input.Revision = updated.Revision
	_, err = repo.Views.UpdateMetricBoard(ctx, viewsActorForAPITest(t, collaborator), board.ID, input)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")
	changed, err := repo.Views.UpdateMetricBoardAccess(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.ViewAccessInput{
		Revision: updated.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "space", Grants: access.Grants, GroupGrants: settings.GroupGrants},
	})
	must(t, err)
	if changed.Revision != updated.Revision+1 || len(changed.GroupGrants) != 1 {
		t.Fatalf("board access revision or retained group changed unexpectedly: %+v", changed)
	}
	_, err = repo.Views.UpdateMetricBoard(ctx, viewsActorForAPITest(t, collaborator), board.ID, input)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Views.MetricBoardRecycleBin(ctx, viewsActorForAPITest(t, reader), spaceScope, viewsmodel.RecordPageQuery{})
	requireMetricSnapshotError(t, err, http.StatusForbidden, "space_admin_required")

	projectBoard, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), projectScope, viewsmodel.MetricBoardInput{Name: "项目范围看板"})
	must(t, err)
	if projectBoard.ProjectID != project.ID || projectBoard.SpaceID != space.ID || projectBoard.AccessMode != "project" {
		t.Fatalf("project board lost its home space or grant mode: %+v", projectBoard)
	}
	_, err = db.ExecContext(ctx, `UPDATE metric_boards SET space_id=$3 WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, projectBoard.ID, otherSpace.ID)
	var violation *pgconn.PgError
	if !errors.As(err, &violation) || violation.Code != "23503" {
		t.Fatalf("expected project and space ownership FK rejection: %v", err)
	}
	spaceBoards, err := repo.Views.MetricBoards(ctx, viewsActorForAPITest(t, admin), spaceScope)
	must(t, err)
	if len(spaceBoards) != 1 || spaceBoards[0].ID != board.ID {
		t.Fatalf("space scope included project board: %+v", spaceBoards)
	}
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "只读看板应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	appBoards, err := repo.Views.MetricBoards(ctx, viewsActorForAPITest(t, app), projectScope)
	must(t, err)
	if len(appBoards) != 1 || appBoards[0].ID != projectBoard.ID || appBoards[0].CanEdit {
		t.Fatalf("application board visibility did not stay in its project: %+v", appBoards)
	}
	limitedScopes := []string{openplatformbiz.ApplicationScopeProjectsRead}
	limitedCredential := installViewFixtureApp(t, repo, admin, project, "仅有项目读取权限的应用", "viewer", limitedScopes)
	limitedApp := issueViewFixtureApp(t, repo, limitedCredential, limitedScopes)
	for _, id := range []string{projectBoard.ID, board.ID, "00000000-0000-7000-8000-0000000000ed"} {
		_, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, limitedApp), id)
		requireMetricSnapshotError(t, err, http.StatusForbidden, "insufficient_scope")
		_, err = repo.Views.MetricBoardCharts(ctx, viewsActorForAPITest(t, limitedApp), id)
		requireMetricSnapshotError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	_, err = repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, app), board.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")

	_, err = repo.Views.MetricBoards(ctx, viewsActorForAPITest(t, app), spaceScope)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "application_operation_forbidden")
	mixed := delegatedViewActorWithoutBearer(t, app, admin)
	_, err = repo.Views.MetricBoard(ctx, mixed, projectBoard.ID)
	requireMetricSnapshotError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = repo.Views.MetricBoards(ctx, mixed, projectScope)
	requireMetricSnapshotError(t, err, http.StatusUnauthorized, "invalid_token")
	projectAccess, err := repo.Views.UpdateMetricBoardAccess(ctx, viewsActorForAPITest(t, admin), projectBoard.ID, viewsmodel.ViewAccessInput{
		Revision: projectBoard.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{
			Mode: "project", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "collaborator"}},
		},
	})
	must(t, err)
	granted, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, reader), projectBoard.ID)
	must(t, err)
	if !granted.CanEdit {
		t.Fatalf("explicit project board collaborator could not edit: %+v", granted)
	}
	_, err = db.ExecContext(ctx, `UPDATE metric_board_member_grants SET project_id=NULL
		WHERE (tenant_id,board_id,member_id)=($1,$2,$3)`, admin.TenantID, projectBoard.ID, reader.MemberID)
	if !errors.As(err, &violation) || violation.Code != "23503" || violation.ConstraintName != "metric_board_member_grants_board_scope_fk" {
		t.Fatalf("project grant bypassed its board owner scope check: %v", err)
	}
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID))
	_, err = repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, reader), projectBoard.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")
	spaceAccessAfterRemoval, err := repo.Views.MetricBoardAccess(ctx, viewsActorForAPITest(t, admin), board.ID)
	must(t, err)
	if len(spaceAccessAfterRemoval.Grants) != 1 || spaceAccessAfterRemoval.Grants[0].MemberID != reader.MemberID {
		t.Fatalf("project membership removal cleared a separate space board grant: %+v", spaceAccessAfterRemoval)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	nowViewer, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, reader), projectBoard.ID)
	must(t, err)
	remaining, err := repo.Views.MetricBoardAccess(ctx, viewsActorForAPITest(t, admin), projectBoard.ID)
	must(t, err)
	if nowViewer.CanEdit || len(remaining.Grants) != 0 {
		t.Fatalf("rejoining the project restored an explicit chart board grant: %+v / %+v", nowViewer, remaining)
	}
	_, err = repo.Views.UpdateMetricBoardAccess(ctx, viewsActorForAPITest(t, admin), projectBoard.ID, viewsmodel.ViewAccessInput{
		Revision: projectAccess.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "restricted"},
	})
	must(t, err)
	_, err = repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, app), projectBoard.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")

	requireMetricSnapshotError(t, repo.Views.DeleteMetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID, updated.Revision), http.StatusConflict, "stale_metric_board_revision")
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_board_delete CHECK (event_type <> 'space.metric_board_deleted') NOT VALID`)
	must(t, err)
	if err := repo.Views.DeleteMetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID, changed.Revision); err == nil || !strings.Contains(err.Error(), "reject_board_delete") {
		t.Fatalf("board delete did not share its outbox transaction: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_board_delete`)
	must(t, err)
	must(t, repo.Views.DeleteMetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID, changed.Revision))
	_, err = repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")
	bin, err := repo.Views.MetricBoardRecycleBin(ctx, viewsActorForAPITest(t, admin), spaceScope, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != board.ID || bin.Items[0].DeletedAt == nil || bin.Items[0].DeletedByMemberID != admin.MemberID {
		t.Fatalf("board deletion receipt missing from recycle bin: %+v", bin)
	}
	_, err = repo.Views.RestoreMetricBoardFromRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, changed.Revision)
	requireMetricSnapshotError(t, err, http.StatusConflict, "stale_metric_board_revision")
	restored, err := repo.Views.RestoreMetricBoardFromRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, bin.Items[0].Revision)
	must(t, err)
	if restored.Revision != changed.Revision+2 || restored.DeletedAt == nil || !restored.DeletedAt.Equal(*bin.Items[0].DeletedAt) {
		t.Fatalf("invalid board restoration receipt: %+v", restored)
	}
	restoredBoard, err := repo.Views.MetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID)
	must(t, err)
	if restoredBoard.AccessMode != "space" || restoredBoard.Filters.CreatedFrom == nil || !restoredBoard.Filters.CreatedFrom.Equal(start) {
		t.Fatalf("board restoration lost access or filters: %+v", restoredBoard)
	}
	spaceAudit, err := repo.Definition.SpaceAudit(ctx, definitionActorForAPITest(t, admin), space.ID, definitionmodel.SpaceAuditQuery{EventType: "space.metric_board_restored"})
	must(t, err)
	if len(spaceAudit.Items) != 1 || spaceAudit.Items[0].Resource.Name != restoredBoard.Name {
		t.Fatalf("board restoration absent from space audit: %+v", spaceAudit)
	}
	spaceDetails, err := repo.Definition.SpaceAuditEvent(ctx, definitionActorForAPITest(t, admin), space.ID, spaceAudit.Items[0].ID)
	must(t, err)
	if len(spaceDetails.Details) != 2 || spaceDetails.Details["boardId"] != board.ID || spaceDetails.Details["revision"] != restored.Revision {
		t.Fatalf("invalid safe space audit details: %+v", spaceDetails)
	}
	projectAudit, err := repo.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "project.metric_board_created"})
	must(t, err)
	if len(projectAudit.Items) != 1 || projectAudit.Items[0].Resource.ID != projectBoard.ID {
		t.Fatalf("project board missing from configuration audit: %+v", projectAudit)
	}
}
