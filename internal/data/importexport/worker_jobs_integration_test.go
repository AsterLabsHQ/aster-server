package importexport_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordImportCancellationSettlesRetryAndRevokesLiveLeaseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor, projects := prepareImportJobProjects(t, ctx, world, 1)
	tenantID, projectID := actor.TenantID(), projects[0]

	// Fail the worker's actual pending -> running transition. The failure
	// settlement must commit independently of the rolled-back business batch.
	_, err := db.ExecContext(ctx, `CREATE FUNCTION fixture_import_start_error() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture import start failure'; END $$;
		CREATE TRIGGER fixture_import_start_error BEFORE UPDATE OF status ON record_import_sessions
		FOR EACH ROW WHEN (NEW.status='running') EXECUTE FUNCTION fixture_import_start_error()`)
	must(t, err)
	failImport := func(key string) string {
		t.Helper()
		session := queueImportJob(t, ctx, world.ImportExport, actor, projectID, key, "Pending")
		worked, err := world.ImportExport.RunNextRecordImport(ctx)
		if !worked || err == nil || !strings.Contains(err.Error(), "fixture import start failure") {
			t.Fatalf("expected a worker failure, worked=%t err=%v", worked, err)
		}
		var retrying bool
		must(t, db.QueryRowContext(ctx, `SELECT j.attempts=1 AND j.lease_token IS NULL AND j.blocked_at IS NULL
			AND j.available_at = s.available_at AND j.available_at > s.queued_at
			FROM background_job_leases j JOIN record_import_sessions s
			ON (j.queue_kind,j.tenant_id,j.scope_id,j.job_key)=('record_import',s.tenant_id,s.project_id,s.id::text)
			WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3::uuid)`,
			tenantID, projectID, session.ID).Scan(&retrying))
		if !retrying {
			t.Fatal("failed import did not enter unowned retry backoff")
		}
		return session.ID
	}
	cancelTwice := func(id string) {
		t.Helper()
		for range 2 {
			result, err := world.ImportExport.CancelRecordImport(ctx, actor, projectID, id)
			must(t, err)
			if result.Status != importexport.RecordImportStatusCanceled || result.SkippedRows != 1 {
				t.Fatalf("cancel did not return the settled import: %+v", result)
			}
			assertImportLeaseAbsent(t, ctx, db, tenantID, projectID, id)
		}
	}
	retryID := failImport("cancel-retry")
	cancelTwice(retryID)

	session := queueImportJob(t, ctx, world.ImportExport, actor, projectID, "cancel-active", "Running")
	store := jobs.NewStore(db, jobs.Policy{})
	lease, err := store.Claim(ctx, jobs.Key{Queue: "record_import", TenantID: tenantID, ScopeID: projectID, ID: session.ID})
	must(t, err)
	if lease == nil {
		t.Fatal("expected active import lease")
	}
	cancelTwice(session.ID)
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	if err := store.Complete(ctx, tx, lease); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("late worker completion after cancellation: %v", err)
	}
	must(t, tx.Rollback())

	expiredID := failImport("expire-pending")
	_, err = db.ExecContext(ctx, `UPDATE record_import_sessions
		SET created_at=clock_timestamp()-interval '8 days',expires_at=clock_timestamp()-interval '1 second'
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, tenantID, projectID, expiredID)
	must(t, err)
	_, err = world.ImportExport.CleanupExpiredRecordImports(ctx)
	must(t, err)
	assertImportLeaseAbsent(t, ctx, db, tenantID, projectID, expiredID)
	for _, id := range []string{retryID, session.ID} {
		assertImportLeaseAbsent(t, ctx, db, tenantID, projectID, id)
		var completions int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
			WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3,'work_item.import_completed')`,
			tenantID, projectID, id).Scan(&completions))
		if completions != 1 {
			t.Fatalf("canceled import %s emitted %d completion events, want 1", id, completions)
		}
	}
}

func assertImportLeaseAbsent(t *testing.T, ctx context.Context, db *sql.DB, tenantID, projectID, id string) {
	t.Helper()
	var exists bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM background_job_leases
		WHERE (queue_kind,tenant_id,scope_id,job_key)=('record_import',$1,$2,$3))`,
		tenantID, projectID, id).Scan(&exists))
	if exists {
		t.Fatalf("settled import %s retained a lease or orphan retry", id)
	}
}

func TestRecordImportTimeoutSettlesAfterRollbackAndStopsAtLimitOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor, projects := prepareImportJobProjects(t, ctx, world, 1)
	projectID := projects[0]
	session := queueImportJob(t, ctx, world.ImportExport, actor, projectID, "timeout", "Expire at write")

	_, err := db.ExecContext(ctx, `CREATE FUNCTION fixture_slow_record_import() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.title='Expire at write' THEN PERFORM pg_sleep(20); END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fixture_slow_record_import BEFORE INSERT ON records FOR EACH ROW EXECUTE FUNCTION fixture_slow_record_import()`)
	must(t, err)

	runTimeout := func() {
		t.Helper()
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		worked, err := world.ImportExport.RunNextRecordImport(attempt)
		if !worked || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected a timed out import attempt; worked=%t, err=%v", worked, err)
		}
	}
	assertOutcome := func(failures int, blocked bool, status string) {
		t.Helper()
		var domainAttempts, durableAttempts, newRecords int
		var gotStatus string
		var backedOff, stopped, unleased bool
		must(t, db.QueryRowContext(ctx, `SELECT s.attempts,s.status,j.attempts,j.blocked_at IS NOT NULL,
			s.available_at > s.queued_at,j.lease_token IS NULL,
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2))
			FROM record_import_sessions s JOIN background_job_leases j
			ON (j.queue_kind,j.tenant_id,j.scope_id,j.job_key)=('record_import',s.tenant_id,s.project_id,s.id::text)
			WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3::uuid)`, actor.TenantID(), projectID, session.ID).
			Scan(&domainAttempts, &gotStatus, &durableAttempts, &stopped, &backedOff, &unleased, &newRecords))
		if domainAttempts != failures || durableAttempts != failures || gotStatus != status || stopped != blocked ||
			(!blocked && !backedOff) || !unleased || newRecords != 0 {
			t.Fatalf("import outcome domain=%d/%s durable=%d blocked=%t backoff=%t unleased=%t records=%d",
				domainAttempts, gotStatus, durableAttempts, stopped, backedOff, unleased, newRecords)
		}
	}

	projectWrite, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer projectWrite.Rollback()
	var lockedProject string
	must(t, projectWrite.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		actor.TenantID(), projectID).Scan(&lockedProject))
	runTimeout()
	assertOutcome(1, false, importexport.RecordImportStatusPending)
	must(t, projectWrite.Rollback())
	worked, err := world.ImportExport.RunNextRecordImport(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker reclaimed an import during persisted backoff")
	}
	_, err = db.ExecContext(ctx, `WITH due AS (
		UPDATE record_import_sessions SET attempts=9,available_at=clock_timestamp()
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) RETURNING id
	) UPDATE background_job_leases SET attempts=9,available_at=clock_timestamp() FROM due
		WHERE (queue_kind,tenant_id,scope_id,job_key)=('record_import',$1,$2,due.id::text)`,
		actor.TenantID(), projectID, session.ID)
	must(t, err)
	runTimeout()
	assertOutcome(10, true, importexport.RecordImportStatusFailed)
	assertTerminalImport(t, db, actor.TenantID(), projectID, session.ID)
	terminal, err := world.ImportExport.RecordImport(ctx, actor, projectID, session.ID)
	must(t, err)
	if terminal.ErrorCode != "import_retry_exhausted" || terminal.SkippedRows != 1 || terminal.FinishedAt == nil {
		t.Fatalf("retry exhaustion did not settle the import: %+v", terminal)
	}

	behindLock := queueImportJob(t, ctx, world.ImportExport, actor, projectID, "locked-final", "Final scope is busy")
	_, err = db.ExecContext(ctx, `INSERT INTO background_job_leases (queue_kind,tenant_id,scope_id,job_key,attempts)
		VALUES ('record_import',$1,$2,$3,9)`, actor.TenantID(), projectID, behindLock.ID)
	must(t, err)
	heldProject, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer heldProject.Rollback()
	must(t, heldProject.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		actor.TenantID(), projectID).Scan(&lockedProject))
	runTimeout()
	var stopped bool
	must(t, db.QueryRowContext(ctx, `SELECT blocked_at IS NOT NULL FROM background_job_leases WHERE
		(queue_kind,tenant_id,scope_id,job_key)=('record_import',$1,$2,$3)`, actor.TenantID(), projectID, behindLock.ID).Scan(&stopped))
	if !stopped {
		t.Fatal("locked project prevented the terminal failure from reaching the DLQ")
	}
	cleaned, err := world.ImportExport.CleanupExpiredRecordImports(ctx)
	must(t, err)
	if cleaned != 0 {
		t.Fatal("maintenance settled a terminal import before the project event write was safe")
	}
	must(t, heldProject.Rollback())
	cleaned, err = world.ImportExport.CleanupExpiredRecordImports(ctx)
	must(t, err)
	if cleaned != 1 {
		t.Fatalf("maintenance settled %d imports after project recovery, want 1", cleaned)
	}
	cleaned, err = world.ImportExport.CleanupExpiredRecordImports(ctx)
	must(t, err)
	atEnd, err := world.ImportExport.RecordImport(ctx, actor, projectID, behindLock.ID)
	must(t, err)
	var completionEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3,'work_item.import_completed')`, actor.TenantID(),
		projectID, behindLock.ID).Scan(&completionEvents))
	if cleaned != 0 || atEnd.Status != importexport.RecordImportStatusFailed ||
		atEnd.ErrorCode != "import_retry_exhausted" || atEnd.SkippedRows != 1 || completionEvents != 1 {
		t.Fatalf("maintenance result %+v, second maintenance=%d, completion events=%d", atEnd, cleaned, completionEvents)
	}
	var deadLetter bool
	must(t, db.QueryRowContext(ctx, `SELECT blocked_at IS NOT NULL AND attempts=10 AND failure_code='record_import_batch_error'
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id,job_key)=('record_import',$1,$2,$3)`,
		actor.TenantID(), projectID, behindLock.ID).Scan(&deadLetter))
	if !deadLetter {
		t.Fatal("maintenance did not preserve the exhausted import's dead letter")
	}
}

func TestRecordImportFinalTimeoutWaitsForProjectAndSettlesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor, projects := prepareImportJobProjects(t, ctx, world, 1)
	tenantID, projectID := actor.TenantID(), projects[0]
	session := queueImportJob(t, ctx, world.ImportExport, actor, projectID, "wait-final", "Final scope recovers")
	_, err := db.ExecContext(ctx, `WITH due AS (
		UPDATE record_import_sessions SET attempts=9
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) RETURNING tenant_id,project_id,id
	) INSERT INTO background_job_leases (queue_kind,tenant_id,scope_id,job_key,attempts)
		SELECT 'record_import',tenant_id,project_id,id::text,9 FROM due`, tenantID, projectID, session.ID)
	must(t, err)

	heldProject, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer heldProject.Rollback()
	var blocker int
	must(t, heldProject.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM projects
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, tenantID, projectID).Scan(&blocker))

	attempt, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	done := make(chan error, 1)
	t.Cleanup(func() { <-done })
	var worked bool
	go func() {
		defer close(done)
		var runErr error
		worked, runErr = world.ImportExport.RunNextRecordImport(attempt)
		done <- runErr
	}()
	// The batch times out on its own project lock. Release the blocker only
	// once the separate settlement transaction is waiting on the same row.
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "SELECT project_scope_is_active(", done)
	must(t, heldProject.Rollback())
	if err := <-done; !worked || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a timed out import attempt; worked=%t, err=%v", worked, err)
	}

	var status, code string
	var attempts, completions int
	var released bool
	must(t, db.QueryRowContext(ctx, `SELECT s.status,COALESCE(s.error_code,''),s.attempts,
		j.attempts=10 AND j.blocked_at IS NOT NULL AND j.lease_token IS NULL AND j.leased_until IS NULL,
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id,event_type)=
			(s.tenant_id,s.project_id,s.id::text,'work_item.import_completed'))
		FROM record_import_sessions s JOIN background_job_leases j
		ON (j.queue_kind,j.tenant_id,j.scope_id,j.job_key)=('record_import',s.tenant_id,s.project_id,s.id::text)
		WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3::uuid)`, tenantID, projectID, session.ID).
		Scan(&status, &code, &attempts, &released, &completions))
	if status != importexport.RecordImportStatusFailed || code != "import_retry_exhausted" || attempts != 10 || !released || completions != 1 {
		t.Fatalf("before maintenance: status=%s code=%s attempts=%d released=%t completion events=%d", status, code, attempts, released, completions)
	}
}

func TestRecordImportMaintenanceReleasesExpiredAndRecycledRunningSlotsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor, projects := prepareImportJobProjects(t, ctx, world, 4)
	sessions := make([]importexportbiz.RecordImportSession, 3)
	for i := range sessions {
		sessions[i] = queueImportJob(t, ctx, world.ImportExport, actor, projects[i], fmt.Sprintf("running-%d", i), "First\nSecond")
	}
	for range sessions {
		worked, err := world.ImportExport.RunNextRecordImportWithLimits(ctx, 1, time.Minute)
		must(t, err)
		if !worked {
			t.Fatal("one-row batch did not advance an admitted import")
		}
	}
	for i, session := range sessions {
		view, err := world.ImportExport.RecordImport(ctx, actor, projects[i], session.ID)
		must(t, err)
		if view.Status != importexport.RecordImportStatusRunning || view.CreatedRows != 1 {
			t.Fatalf("batch rotation failed to yield, import %d is %+v", i, view)
		}
	}
	_, err := db.ExecContext(ctx, `WITH expired AS (
		UPDATE record_import_sessions SET attempts=1,created_at=clock_timestamp()-interval '8 days',expires_at=clock_timestamp()-interval '1 second'
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) RETURNING tenant_id,project_id,id
	) INSERT INTO background_job_leases (queue_kind,tenant_id,scope_id,job_key,attempts,available_at)
		SELECT 'record_import',tenant_id,project_id,id::text,1,clock_timestamp()+interval '1 hour' FROM expired`,
		actor.TenantID(), projects[0], sessions[0].ID)
	must(t, err)
	owner := definitionActorForTest(testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID})
	lifecycle, err := world.Definition.ProjectLifecycle(ctx, owner, projects[1])
	must(t, err)
	_, err = world.Definition.DeleteProject(ctx, owner, projects[1], lifecycle.Revision)
	must(t, err)
	// An unavailable session must cease consuming capacity even before cleanup.
	fresh := queueImportJob(t, ctx, world.ImportExport, actor, projects[3], "fresh", "New work")
	count, err := world.ImportExport.CleanupExpiredRecordImports(ctx)
	must(t, err)
	if count != 2 {
		t.Fatalf("maintenance finalized %d abandoned sessions, want 2", count)
	}
	assertImportLeaseAbsent(t, ctx, db, actor.TenantID(), projects[0], sessions[0].ID)
	for i := range 2 {
		var state, code string
		var skipped int
		var finished bool
		must(t, db.QueryRowContext(ctx, `SELECT status,error_code,skipped_rows,finished_at IS NOT NULL
			FROM record_import_sessions WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`,
			actor.TenantID(), projects[i], sessions[i].ID).Scan(&state, &code, &skipped, &finished))
		if state != importexport.RecordImportStatusPartiallySucceeded || code != "import_scope_unavailable" || skipped != 1 || !finished {
			t.Fatalf("abandoned import %d state=%q code=%q skipped=%d finished=%t", i, state, code, skipped, finished)
		}
	}
	drainRecordImports(t, ctx, world.ImportExport, 5)
	view, err := world.ImportExport.RecordImport(ctx, actor, projects[3], fresh.ID)
	must(t, err)
	if view.Status != importexport.RecordImportStatusSucceeded || view.CreatedRows != 1 {
		t.Fatalf("healthy import could not advance after stale scopes were skipped: %+v", view)
	}
}

func TestIncompleteRecordImportLimitsAreScopedAndReleasedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	first := createApplicationImportProject(t, world, owner, "Quota first")
	second := createApplicationImportProject(t, world, owner, "Quota second")
	third := createApplicationImportProject(t, world, owner, "Quota third")
	scopes := []string{"work_items:write", "work_items:read"}
	credential := installLinkTestApplication(t, world, owner, first, "Import capacity", "editor", scopes)
	for _, projectID := range []string{second.ID, third.ID} {
		_, err := world.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(owner), owner.RequestID,
			credential.Installation.ID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
		must(t, err)
	}
	installation := issueEventTestPrincipal(t, world, credential, scopes)
	appActor, memberActor := importExportActorForTest(t, installation), importExportActorForTest(t, owner)
	create := func(actor importexportbiz.Actor, projectID string) (importexportbiz.RecordImportSession, error) {
		return world.ImportExport.CreateRecordImport(ctx, actor, projectID, importexportbiz.CreateRecordImportInput{
			TypeID: "bug", FileName: "scope-cap.csv", Content: strings.NewReader("__title\nOne item\n"),
		})
	}
	var cancelID string
	for _, projectID := range []string{first.ID, second.ID} {
		for range 20 {
			session, err := create(appActor, projectID)
			must(t, err)
			cancelID = session.ID
		}
		_, err := create(memberActor, projectID)
		assertImportErrorCode(t, err, http.StatusConflict, "record_import_session_limit")
	}
	_, err := create(appActor, third.ID)
	assertImportErrorCode(t, err, http.StatusConflict, "record_import_session_limit")
	_, err = create(memberActor, third.ID)
	must(t, err)
	_, err = world.ImportExport.CancelRecordImport(ctx, appActor, second.ID, cancelID)
	must(t, err)
	_, err = create(appActor, third.ID)
	must(t, err)
}

func prepareImportJobProjects(t *testing.T, ctx context.Context, world *projectfixture.World, count int) (importexportbiz.Actor, []string) {
	t.Helper()
	member := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := definitionActorForTest(member)
	space, err := world.Definition.CreateSpace(ctx, owner, "Import jobs")
	must(t, err)
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, owner, space.ID, projectfixture.SampleDefinition())
	must(t, err)
	keys := make([]string, 0, count)
	for i := range count {
		project, err := world.Definition.CreateProject(ctx, owner, configmodel.CreateProjectInput{
			Name: fmt.Sprintf("Import jobs %d", i), SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		keys = append(keys, project.ID)
	}
	return importExportActorForTest(t, member), keys
}

func queueImportJob(t *testing.T, ctx context.Context, importer *importexport.Service, actor importexportbiz.Actor, projectID, key, titles string) importexportbiz.RecordImportSession {
	t.Helper()
	session, err := importer.CreateRecordImport(ctx, actor, projectID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: key + ".csv", Content: strings.NewReader("__title\n" + titles + "\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, actor, projectID, session.ID)
	must(t, err)
	queued, err := importer.ApplyRecordImport(ctx, actor, projectID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: key,
	})
	must(t, err)
	return queued
}
