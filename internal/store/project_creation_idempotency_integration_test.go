package store_test

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func exerciseProjectCreationIdempotency(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, other store.Principal) {
	t.Helper()
	ctx := t.Context()
	create := func(actor store.Principal, input store.CreateProjectInput) store.Project {
		t.Helper()
		result, err := createProjectInOwnSpace(repo, ctx, actor, input)
		must(t, err)
		return result
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var result int
		must(t, db.QueryRowContext(ctx, query, args...).Scan(&result))
		return result
	}
	const key = "project-create.1"
	input := store.CreateProjectInput{Name: "  并发幂等项目  ", IdempotencyKey: key}
	explicitBlank := store.CreateProjectInput{Name: "并发幂等项目", TemplateID: "blank", IdempotencyKey: key}
	// Concurrent requests target one space prepared beforehand.
	concurrentSpaceID, spaceErr := projectTestSpace(ctx, repo, owner, explicitBlank.Name)
	must(t, spaceErr)
	input.SpaceID, explicitBlank.SpaceID = concurrentSpaceID, concurrentSpaceID
	start := make(chan struct{})
	type creation struct {
		project store.Project
		err     error
	}
	results := make(chan creation, 6)
	for _, request := range []store.CreateProjectInput{input, explicitBlank, input, explicitBlank, input, explicitBlank} {
		go func() {
			<-start
			project, err := createProjectInOwnSpace(repo, ctx, owner, request)
			results <- creation{project, err}
		}()
	}
	close(start)
	first := <-results
	must(t, first.err)
	for range 5 {
		result := <-results
		must(t, result.err)
		if result.project != first.project {
			t.Fatalf("concurrent requests produced different projects: %+v and %+v", first.project, result.project)
		}
	}
	if first.project.ID == "" || first.project.Name != explicitBlank.Name || first.project.SpaceID == "" ||
		count(`SELECT count(*) FROM spaces WHERE tenant_id = $1 AND name = $2`, owner.TenantID, first.project.Name) != 1 ||
		count(`SELECT count(*) FROM projects WHERE tenant_id = $1 AND name = $2`, owner.TenantID, first.project.Name) != 1 ||
		count(`SELECT count(*) FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2`, owner.TenantID, first.project.ID) != 1 ||
		count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.created'`, owner.TenantID, first.project.ID) != 1 ||
		count(`SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.created'`, owner.TenantID, first.project.ID) != 1 ||
		count(`SELECT count(*) FROM project_creation_idempotency WHERE (tenant_id, member_id, key, project_id) = ($1, $2, $3, $4) AND created_at IS NOT NULL`,
			owner.TenantID, owner.MemberID, key, first.project.ID) != 1 {
		t.Fatalf("expected one space, project, initial config, receipt and event: %+v", first.project)
	}
	builtinV1 := explicitBlank
	builtinV1.TemplateRevision = 1
	if replay := create(owner, builtinV1); replay != first.project || replay.TemplateRevision != 0 || replay.TemplateID != "" {
		t.Fatalf("built-in v1 did not preserve the implicit request and provenance contract: %+v", replay)
	}
	builtinV1.TemplateRevision = 2
	_, err := createProjectInOwnSpace(repo, ctx, owner, builtinV1)
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_template_revision")
	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "另一个空间")
	must(t, err)
	for _, changed := range []store.CreateProjectInput{
		{Name: "另一个项目", IdempotencyKey: key},
		{Name: explicitBlank.Name, TemplateID: "software", IdempotencyKey: key},
		{Name: explicitBlank.Name, SpaceID: otherSpace.ID, IdempotencyKey: key},
	} {
		_, err := createProjectInOwnSpace(repo, ctx, owner, changed)
		requireSpaceError(t, err, http.StatusConflict, "idempotency_conflict")
	}
	for _, actor := range []store.Principal{editor, other} {
		// Each member creates the same request in a space of its own.
		ownBlank, ownInput := explicitBlank, input
		ownBlank.SpaceID, ownInput.SpaceID = "", ""
		if own := create(actor, ownBlank); own.ID == first.project.ID || create(actor, ownInput) != own {
			t.Fatalf("project creation key was not tenant/member scoped for %+v: %+v", actor, own)
		}
	}
	_, err = createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "非法幂等键", IdempotencyKey: "not a token"})
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_idempotency_key")

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), first.project.ID, editor.MemberID, "admin")
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(editor), first.project.ID, owner.MemberID))
	_, err = createProjectInOwnSpace(repo, ctx, owner, explicitBlank)
	requireSpaceError(t, err, http.StatusNotFound, "project_not_found")
	_, err = createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "幂等键不能探测原项目", IdempotencyKey: key})
	requireSpaceError(t, err, http.StatusNotFound, "project_not_found")

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "幂等键的版本模板空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft, err = saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
	must(t, err)
	direct := store.CreateProjectInput{Name: "空白项目", SpaceID: space.ID, IdempotencyKey: "blank-project"}
	project := create(owner, direct)
	if create(owner, direct) != project {
		t.Fatal("blank project creation did not replay")
	}
	draft.Types[0].Name = "版本二缺陷"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{ProjectID: project.ID, Name: "幂等空间模板"})
	must(t, err)
	fromTemplate := store.CreateProjectInput{Name: "从项目模板建项", SpaceID: space.ID, TemplateID: template.ID, IdempotencyKey: "template-source"}
	copy := create(owner, fromTemplate)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), copy.ID)
	must(t, err)
	if create(owner, fromTemplate) != copy {
		t.Fatalf("template replay lost its pinned version: %+v", config)
	}
	fromTemplate.TemplateID = "blank"
	_, err = createProjectInOwnSpace(repo, ctx, owner, fromTemplate)
	requireSpaceError(t, err, http.StatusConflict, "idempotency_conflict")

	// Fail the final write, after project creation, configuration, audit and the outbox.
	_, err = db.ExecContext(ctx, `ALTER TABLE project_creation_idempotency ADD CONSTRAINT test_reject_creation_key CHECK (key <> 'atomic-rollback')`)
	must(t, err)
	rollback, err := inProjectSpace(ctx, repo, owner, store.CreateProjectInput{Name: "失败后重试的项目", IdempotencyKey: "atomic-rollback"})
	must(t, err)
	auditQuery := `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND event_type = 'project.created'`
	outboxQuery := `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND event_type = 'project.created'`
	auditBefore, outboxBefore := count(auditQuery, owner.TenantID), count(outboxQuery, owner.TenantID)
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), rollback)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "test_reject_creation_key" {
		t.Fatalf("expected late transaction failure, got %v", err)
	}
	if count(`SELECT count(*) FROM projects WHERE tenant_id = $1 AND name = $2`, owner.TenantID, rollback.Name) != 0 ||
		count(auditQuery, owner.TenantID) != auditBefore || count(outboxQuery, owner.TenantID) != outboxBefore ||
		count(`SELECT count(*) FROM project_creation_idempotency WHERE tenant_id = $1 AND key = $2`, owner.TenantID, rollback.IdempotencyKey) != 0 {
		t.Fatal("failed project creation left partial effects")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE project_creation_idempotency DROP CONSTRAINT test_reject_creation_key`)
	must(t, err)
	rollback.TemplateID = "software"
	if recovered := create(owner, rollback); create(owner, rollback) != recovered {
		t.Fatal("failed creation consumed its key")
	}
}
