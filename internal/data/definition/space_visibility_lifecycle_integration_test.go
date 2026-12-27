package definition_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestSpaceVisibilityLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.OpenWithTracer(t, ctx, pgfixture.BackendPIDTracer{})
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "space-visibility"}
	active, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "Space scope project", TemplateID: "software"})
	must(t, err)
	parked, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "Individually recycled project", SpaceID: active.SpaceID})
	must(t, err)
	deleted, err := repo.Definition.DeleteProject(ctx, definitionActorForTest(owner), parked.ID, parked.LifecycleRevision)
	must(t, err)
	work, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), active.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Original work"}, "")
	must(t, err)
	settings, err := repo.Definition.SpaceSettings(ctx, definitionActorForTest(owner), active.SpaceID)
	must(t, err)
	credential := installLinkTestApplication(t, repo, owner, active, "Space scope application", "editor", []string{
		"projects:read", "work_items:read", "work_items:write",
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	assertProject := func(actor testworld.Actor, id string, wantRevision int64) {
		t.Helper()
		projects, err := repo.Definition.Projects(ctx, definitionActorForTest(actor))
		must(t, err)
		index := slices.IndexFunc(projects, func(project definitionmodel.Project) bool { return project.ID == id })
		if (index >= 0) != (wantRevision > 0) || index >= 0 && projects[index].LifecycleRevision != wantRevision {
			t.Fatalf("unexpected project visibility or lifecycle revision (id=%s app=%t expected revision=%d): %+v", id, actor.IsApplication(), wantRevision, projects)
		}
	}
	for _, actor := range []testworld.Actor{owner, app} {
		assertProject(actor, active.ID, active.LifecycleRevision)
	}

	// Hold the project row while changing its parent space, with no update to the child row itself.
	transition, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer transition.Rollback()
	var lockedID string
	must(t, transition.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		owner.TenantID, active.ID).Scan(&lockedID))
	_, err = transition.ExecContext(ctx, `UPDATE spaces SET deleted_at=statement_timestamp(), deleted_by_member_id=$3, lifecycle_revision=2
		WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, active.SpaceID, owner.MemberID)
	must(t, err)
	writerCtx, cancelWriter := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWriter()
	pids := make(chan int32, 1)
	writeResult := make(chan error, 1)
	go func() {
		_, err := repo.WorkItems.CreateWorkItem(pgfixture.WithBackendPIDTrace(writerCtx, pids), workItemActor(owner), active.ID,
			workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Writer waiting on the child lock"}, "")
		writeResult <- err
	}()
	var pid int32
	select {
	case pid = <-pids:
	case err := <-writeResult:
		t.Fatalf("record creation returned before reaching PostgreSQL: %v", err)
	case <-writerCtx.Done():
		t.Fatal("record creation never reached PostgreSQL")
	}
	for {
		var blocked bool
		must(t, db.QueryRowContext(writerCtx, `SELECT cardinality(pg_blocking_pids($1))>0`, pid).Scan(&blocked))
		if blocked {
			break
		}
		select {
		case err := <-writeResult:
			t.Fatalf("record creation bypassed the held project lock: %v", err)
		case <-writerCtx.Done():
			t.Fatal("record creation did not wait on the project lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	must(t, transition.Commit())
	select {
	case err := <-writeResult:
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	case <-writerCtx.Done():
		t.Fatal("record creation did not recheck scope after the project lock")
	}
	spaces, err := repo.Definition.Spaces(ctx, definitionActorForTest(owner))
	must(t, err)
	if slices.ContainsFunc(spaces, func(space definitionmodel.Space) bool { return space.ID == active.SpaceID }) {
		t.Fatalf("ordinary directory exposed a recycled space: %+v", spaces)
	}
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(owner), active.SpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.SpaceAccessRequests(ctx, definitionActorForTest(owner), active.SpaceID, definitionfixture.SpaceAccessRequestQuery{})
	requireDomainError(t, err, http.StatusNotFound, "space_access_request_unavailable")
	_, err = repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForTest(owner), active.SpaceID, "parked-space-request", definitionfixture.SubmitSpaceAccessRequestInput{Reason: "Blocked applicant"})
	requireDomainError(t, err, http.StatusNotFound, "space_access_request_unavailable")
	_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(owner), active.SpaceID, definitionfixture.UpdateSpaceSettingsInput{
		ExpectedRevision: settings.Revision, Name: "Blocked rename", BaseTimeZone: "UTC",
	})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "Blocked child", SpaceID: active.SpaceID})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	for _, actor := range []testworld.Actor{owner, app} {
		assertProject(actor, active.ID, 0)
		_, err = repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(actor), active.ID, workitemqueryfixture.RecordQueryInput{})
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), active.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Blocked write"}, "")
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	}
	assertProject(owner, schema.DemoProjectID, 1)
	_, err = repo.Definition.ProjectLifecycle(ctx, definitionActorForTest(owner), active.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	bin, err := repo.Definition.ProjectRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 0 {
		t.Fatalf("project recycle bin exposed a child of a recycled space: %+v", bin)
	}
	_, err = repo.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForTest(owner), parked.ID, deleted.Revision)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	_, err = db.ExecContext(ctx, `UPDATE spaces SET deleted_at=NULL, deleted_by_member_id=NULL, lifecycle_revision=3
		WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, active.SpaceID)
	must(t, err)
	for _, actor := range []testworld.Actor{owner, app} {
		assertProject(actor, active.ID, active.LifecycleRevision)
	}
	assertProject(owner, parked.ID, 0)
	bin, err = repo.Definition.ProjectRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != parked.ID || bin.Items[0].Revision != deleted.Revision {
		t.Fatalf("space restoration changed the independent project lifecycle: %+v", bin)
	}
	records, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(app), active.ID, workitemqueryfixture.RecordQueryInput{})
	must(t, err)
	if len(records.Items) != 1 || records.Items[0].ID != work.ID || records.Items[0].Revision != work.Revision {
		t.Fatalf("restored space lost the original work item or revision: %+v", records.Items)
	}
}
