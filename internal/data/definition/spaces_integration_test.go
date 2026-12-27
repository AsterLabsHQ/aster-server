package definition_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpacesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	for range 2 {
		must(t, schema.Migrate(ctx, db))
	}
	seedDefinitionTemplateScenarioMembers(t, ctx, db)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: "legacy", MemberID: "owner"}
	editor := testworld.Actor{TenantID: "legacy", MemberID: "editor"}
	viewer := testworld.Actor{TenantID: "legacy", MemberID: "viewer"}
	ungranted := testworld.Actor{TenantID: "legacy", MemberID: "ungranted"}
	other := testworld.Actor{TenantID: "other", MemberID: "owner"}
	fixture, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "配置项目"})
	must(t, err)
	fixtureID, fixtureSpaceID := fixture.ID, fixture.SpaceID
	for _, member := range []struct {
		id   string
		role string
	}{{editor.MemberID, "editor"}, {viewer.MemberID, "viewer"}} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), fixtureSpaceID, member.id, "member")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), fixtureID, member.id, member.role)
		must(t, err)
	}
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), fixtureID)
	must(t, err)
	_, err = adoptDefinitionFixture(ctx, repo, owner, fixtureID, config.Revision, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "type", Key: "type", Name: "事项"}},
	})
	must(t, err)
	entryInput := workitemmodel.CreateWorkItemInput{TypeID: "type", Title: "既有事项", AssigneeIDs: []string{editor.MemberID}}
	entry, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), fixtureID, entryInput, "fixture-create")
	must(t, err)

	for _, test := range []struct {
		actor testworld.Actor
		role  string
	}{{owner, "admin"}, {editor, "member"}, {viewer, "member"}} {
		spaces, err := repo.Definition.Spaces(ctx, definitionActorForTest(test.actor))
		must(t, err)
		if !slices.Equal(spaces, []definitionmodel.Space{{ID: fixtureSpaceID, Name: fixture.Name, Role: test.role, LifecycleRevision: 1}}) {
			t.Fatalf("wrong project space for %s: %+v", test.actor.MemberID, spaces)
		}
	}
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(editor), fixtureID)
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(editor), fixtureID)
	must(t, err)
	if workspace.Project.SpaceID != fixtureSpaceID || workspace.Role != "editor" || len(projectRecords) != 1 || projectRecords[0].ID != entry.ID {
		t.Fatalf("workspace lost project role or record: %+v", workspace)
	}
	myWork, err := repo.WorkItemProjects.MyWork(ctx, workItemActor(editor), workitemmodel.MyWorkQuery{})
	must(t, err)
	if len(myWork.Items) != 1 || myWork.Items[0].Project.SpaceID != fixtureSpaceID || myWork.Items[0].Record.ID != entry.ID {
		t.Fatalf("missing project space in my work: %+v", myWork)
	}
	replay, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), fixtureID, entryInput, "fixture-create")
	must(t, err)
	if replay.ID != entry.ID || replay.Revision != entry.Revision {
		t.Fatalf("create replay changed the member idempotency response: %+v", replay)
	}
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(owner), fixtureID, replay.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Actor != (workitemmodel.RecordHistoryActor{ID: "owner", Name: "负责人"}) {
		t.Fatalf("record history did not preserve its member actor: %+v", history)
	}
	_, err = repo.Definition.SpaceMemberCandidates(ctx, definitionActorForTest(viewer), fixtureSpaceID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	members, err := repo.Definition.SpaceMembers(ctx, definitionActorForTest(viewer), fixtureSpaceID)
	must(t, err)
	if len(members) != 3 || !slices.ContainsFunc(members, func(member definitionfixture.SpaceMember) bool { return member.ID == "owner" && member.Role == "admin" }) {
		t.Fatalf("wrong project space members: %+v", members)
	}
	_, err = repo.Definition.SpaceMembers(ctx, definitionActorForTest(ungranted), fixtureSpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.SpaceMembers(ctx, definitionActorForTest(other), fixtureSpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "  产品研发  ")
	must(t, err)
	if space.Name != "产品研发" || space.Role != "admin" || space.ID == "" {
		t.Fatalf("wrong created space: %+v", space)
	}
	candidates, err := repo.Definition.SpaceMemberCandidates(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	if len(candidates) != 3 || slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool {
		return member.ID == owner.MemberID || member.ID == "outside"
	}) {
		t.Fatalf("wrong candidate scope: %+v", candidates)
	}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, "outside", "member")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "viewer")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_role_definition")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(editor), space.ID, viewer.MemberID, "admin")
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	memberProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(editor), configmodel.CreateProjectInput{Name: "空间成员建项", SpaceID: space.ID})
	must(t, err)
	if memberProject.SpaceID != space.ID {
		t.Fatalf("space member could not create a project in the space: %+v", memberProject)
	}
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "未选空间"})
	requireDomainError(t, err, http.StatusBadRequest, "project_space_required")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(other), configmodel.CreateProjectInput{Name: "跨租户禁止", SpaceID: space.ID})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('other', 'cross-space', '非法跨租户归属', $1)`, space.ID)
	var fk *pgconn.PgError
	if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "projects_space_fk" {
		t.Fatalf("database did not enforce space tenancy reference: %v", err)
	}

	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "显式归属项目", SpaceID: space.ID})
	must(t, err)
	if project.SpaceID != space.ID || project.ID == space.ID {
		t.Fatalf("wrong explicit project ownership: %+v", project)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(editor), project.ID)
	requireStatus(t, err, http.StatusNotFound)
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(owner), fixtureSpaceID, editor.MemberID))
	_, err = repo.Definition.SpaceMembers(ctx, definitionActorForTest(editor), fixtureSpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	workspace, err = repo.WorkItems.Workspace(ctx, workItemActor(editor), fixtureID)
	must(t, err)
	if workspace.Role != "editor" || workspace.Project.SpaceID != fixtureSpaceID {
		t.Fatalf("space membership removal changed independent project access: %+v", workspace)
	}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, owner.MemberID, "member")
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	requireDomainError(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, owner.MemberID), http.StatusConflict, "last_space_admin")

	var eventSpace string
	must(t, db.QueryRowContext(ctx, `SELECT payload->'data'->>'spaceId' FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.created'`, owner.TenantID, project.ID).Scan(&eventSpace))
	if eventSpace != space.ID {
		t.Fatalf("wrong project creation event ownership: %q", eventSpace)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_space_test_event CHECK (event_type <> 'project.created') NOT VALID`)
	must(t, err)
	_, createErr := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "失败时应回滚", SpaceID: space.ID})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_space_test_event`)
	must(t, err)
	if createErr == nil {
		t.Fatal("forced project creation failure did not abort")
	}
	var orphanCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND name = '失败时应回滚'`, owner.TenantID).Scan(&orphanCount))
	if orphanCount != 0 {
		t.Fatalf("project rollback left %d projects", orphanCount)
	}
	projects, err := repo.Definition.Projects(ctx, definitionActorForTest(owner))
	must(t, err)
	if !slices.Contains(projects, project) {
		t.Fatalf("project list lost creation scopes: %+v", projects)
	}

	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "admin")
	must(t, err)
	promoted, err := repo.Definition.CreateProject(ctx, definitionActorForTest(editor), configmodel.CreateProjectInput{Name: "空间管理员建项", SpaceID: space.ID})
	must(t, err)
	if promoted.SpaceID != space.ID {
		t.Fatalf("new space admin could not create owned project: %+v", promoted)
	}
	demotions := make(chan error, 2)
	for _, actor := range []testworld.Actor{owner, editor} {
		go func() {
			_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForTest(actor), space.ID, actor.MemberID, "member")
			demotions <- err
		}()
	}
	firstErr, secondErr := <-demotions, <-demotions
	if firstErr == nil {
		requireDomainError(t, secondErr, http.StatusConflict, "last_space_admin")
	} else {
		must(t, secondErr)
		requireDomainError(t, firstErr, http.StatusConflict, "last_space_admin")
	}
	t.Run("space creation idempotency", func(t *testing.T) {
		count := func(query string, args ...any) int {
			t.Helper()
			var result int
			must(t, db.QueryRowContext(ctx, query, args...).Scan(&result))
			return result
		}
		const key = "space-create.1"
		start := make(chan struct{})
		type creation struct {
			space definitionmodel.Space
			err   error
		}
		results := make(chan creation, 6)
		for _, name := range []string{"  并发幂等空间  ", "并发幂等空间", "  并发幂等空间  ", "并发幂等空间", "  并发幂等空间  ", "并发幂等空间"} {
			go func() {
				<-start
				created, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), name, key)
				results <- creation{created, err}
			}()
		}
		close(start)
		first := <-results
		must(t, first.err)
		for range 5 {
			result := <-results
			must(t, result.err)
			if result.space != first.space {
				t.Fatalf("concurrent requests produced different spaces: %+v and %+v", first.space, result.space)
			}
		}
		if first.space.ID == "" || first.space.Name != "并发幂等空间" || first.space.Role != "admin" ||
			count(`SELECT count(*) FROM spaces WHERE tenant_id = $1 AND name = $2`, owner.TenantID, first.space.Name) != 1 {
			t.Fatalf("expected one space for concurrent idempotent create: %+v", first.space)
		}
		replay, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "并发幂等空间", key)
		must(t, err)
		if replay != first.space {
			t.Fatalf("space creation replay returned %+v, want %+v", replay, first.space)
		}
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "另一个幂等空间", key)
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

		for _, actor := range []testworld.Actor{editor, other} {
			own, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "并发幂等空间", key)
			must(t, err)
			ownReplay, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "  并发幂等空间  ", key)
			must(t, err)
			if own.ID == first.space.ID || ownReplay != own {
				t.Fatalf("space creation key was not tenant/member scoped for %+v: %+v", actor, own)
			}
		}
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "非法幂等键", "not a token")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_idempotency_key")

		// A member who lost access must not replay or probe the original request name.
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), first.space.ID, editor.MemberID, "admin")
		must(t, err)
		must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(editor), first.space.ID, owner.MemberID))
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "并发幂等空间", key)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "幂等键不能探测原空间", key)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")

		// A deleted space cannot be replayed or probed either.
		const deletedKey = "space-create.deleted"
		deletedSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "待删除幂等空间", deletedKey)
		must(t, err)
		_, err = repo.Definition.DeleteSpace(ctx, definitionActorForTest(owner), deletedSpace.ID,
			definitionfixture.DeleteSpaceInput{Revision: 1, ConfirmName: deletedSpace.Name})
		must(t, err)
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), deletedSpace.Name, deletedKey)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
		_, err = repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "其他名称", deletedKey)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	})
	t.Run("project creation idempotency", func(t *testing.T) {
		exerciseProjectCreationIdempotency(t, db, repo, owner, editor, other)
	})
	t.Run("project creation preview validates current dependencies", func(t *testing.T) {
		exerciseProjectCreationPreview(t, db, repo, owner, editor, other)
	})
}
