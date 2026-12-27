package crossspace_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6CrossSpaceFieldWorkersShareScopesAndLockRecordPairsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	pause := &crossSpaceFieldClaimPause{reached: make(chan struct{}), resume: make(chan struct{})}
	db := pgfixture.OpenWithTracer(t, ctx, pause)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name)
		must(t, err)
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, projectfixture.SampleDefinition())
		must(t, err)
		return project
	}
	left, right := newProject("Independent CrossSpace left"), newProject("Independent CrossSpace right")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), left.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "Bidirectional evidence", ReverseName: "Evidence source",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, ProjectID: left.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, ProjectID: right.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	configure := func(direction, sourceSpace, targetSpace string) {
		t.Helper()
		grant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), sourceSpace, relation.ID, direction, crossspacemodel.CrossSpaceSyncGrantInput{
			Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"},
		})
		must(t, err)
		_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), targetSpace, relation.ID, direction, crossspacemodel.CrossSpaceSyncRuleInput{
			Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
			Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
		})
		must(t, err)
	}
	configure(crossspacemodel.CrossSpaceSyncSourceToTarget, left.SpaceID, right.SpaceID)
	configure(crossspacemodel.CrossSpaceSyncTargetToSource, right.SpaceID, left.SpaceID)
	type linkedRecords struct{ left, right workitemmodel.Record }
	newPair := func(title string) linkedRecords {
		t.Helper()
		create := func(projectID string) workitemmodel.Record {
			t.Helper()
			item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), projectID, workitemmodel.CreateWorkItemInput{
				TypeID: "bug", Title: title,
			}, "")
			must(t, err)
			return item
		}
		pair := linkedRecords{left: create(left.ID), right: create(right.ID)}
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), left.ID, pair.left.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: right.ID, TargetRecordID: pair.right.ID,
		})
		must(t, err)
		return pair
	}
	update := func(projectID string, item workitemmodel.Record, value string) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, item.ID)
		must(t, err)
		raw, err := json.Marshal(value)
		must(t, err)
		_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, item.ID, workitemtx.UpdateRecordTxInput{
			Revision: current.Revision, Values: map[string]json.RawMessage{"evidence": raw},
		})
		must(t, err)
	}
	assertEvidence := func(projectID string, item workitemmodel.Record, want string) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, item.ID)
		must(t, err)
		var value string
		must(t, json.Unmarshal(current.Values["evidence"], &value))
		if value != want {
			t.Fatalf("work item %s evidence = %q, want %q", item.ID, value, want)
		}
	}
	claim := func() {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected a ready CrossSpace job")
		}
	}

	blocked, independent := newPair("Blocked pair"), newPair("Independent pair")
	update(left.ID, blocked.left, "blocked")
	update(left.ID, independent.left, "independent")
	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	var lockedID string
	must(t, barrier.QueryRowContext(ctx, `SELECT id FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`, owner.TenantID, left.ID, blocked.left.ID).Scan(&lockedID))
	for _, scope := range []struct{ query, leftID, rightID string }{
		{`SELECT COUNT(*) FROM (SELECT id FROM projects WHERE tenant_id = $1 AND id IN ($2,$3) FOR SHARE) scope`, left.ID, right.ID},
		{`SELECT COUNT(*) FROM (SELECT id FROM spaces WHERE tenant_id = $1 AND id IN ($2,$3) FOR SHARE) scope`, left.SpaceID, right.SpaceID},
	} {
		var count int
		must(t, barrier.QueryRowContext(ctx, scope.query, owner.TenantID, scope.leftID, scope.rightID).Scan(&count))
		if count != 2 {
			t.Fatalf("locked %d endpoint scopes, want 2", count)
		}
	}
	claim()
	assertEvidence(right.ID, independent.right, "independent")
	var pending string
	var attempts int
	must(t, db.QueryRowContext(ctx, `SELECT status, attempts FROM cross_space_sync_jobs
		WHERE (tenant_id,source_project_id,source_record_id)=($1,$2,$3)`, owner.TenantID, left.ID, blocked.left.ID).
		Scan(&pending, &attempts))
	if pending != "pending" || attempts != 0 {
		t.Fatalf("busy pair consumed a retry: status=%s attempts=%d", pending, attempts)
	}
	must(t, barrier.Commit())
	claim()
	assertEvidence(right.ID, blocked.right, "blocked")

	overlap, separate := newPair("Reverse overlap"), newPair("Separate worker pair")
	update(left.ID, overlap.left, "older source")
	update(right.ID, overlap.right, "newer target")
	update(left.ID, separate.left, "second worker")
	type result struct {
		worked bool
		err    error
	}
	first := make(chan result, 1)
	go func() {
		worked, err := crossSpace.RunNextCrossSpaceSync(context.WithValue(ctx, crossSpacePauseWorker{}, true))
		first <- result{worked: worked, err: err}
	}()
	select {
	case <-pause.reached:
	case out := <-first:
		t.Fatalf("worker reached no record fence before completing: %+v", out)
	case <-ctx.Done():
		t.Fatal("worker did not reach the claim fence")
	}
	defer func() {
		select {
		case <-pause.resume:
		default:
			close(pause.resume)
		}
	}()

	current, err := world.WorkItems.Record(ctx, workItemActor(owner), right.ID, independent.right.ID)
	must(t, err)
	title := "Foreground update while the CrossSpace worker holds its locks"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), right.ID, current.ID, workitemtx.UpdateRecordTxInput{
		Revision: current.Revision, Title: &title,
	})
	must(t, err)
	claim()
	assertEvidence(right.ID, separate.right, "second worker")
	worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("a second worker processed an overlapping reverse job before the first released its records")
	}
	close(pause.resume)
	out := <-first
	must(t, out.err)
	if !out.worked {
		t.Fatal("first worker did not finish its claimed job")
	}
	claim()
	assertEvidence(left.ID, overlap.left, "newer target")
	assertEvidence(right.ID, overlap.right, "newer target")
	worked, err = crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("CrossSpace composed a duplicate receipt or re-enqueued its own field update")
	}
	var done, skipped int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE status = 'succeeded' AND code = 'applied' AND attempts = 1),
		count(*) FILTER (WHERE status = 'skipped' AND code = 'target_field_changed' AND attempts = 1)
		FROM cross_space_sync_jobs WHERE tenant_id = $1
		AND ((source_project_id,source_record_id)=($2,$3) OR (source_project_id,source_record_id)=($4,$5))`,
		owner.TenantID, left.ID, overlap.left.ID, right.ID, overlap.right.ID).Scan(&done, &skipped))
	if done != 1 || skipped != 1 {
		t.Fatalf("expected one apply and one stale-target skip, got applied=%d skipped=%d", done, skipped)
	}
}

type crossSpacePauseWorker struct{}

type crossSpaceFieldClaimPause struct {
	reached chan struct{}
	resume  chan struct{}
	waiting atomic.Bool
}

func (p *crossSpaceFieldClaimPause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if ctx.Value(crossSpacePauseWorker{}) == true &&
		strings.HasPrefix(query.SQL, "SELECT COALESCE(source_event_id,'')") &&
		p.waiting.CompareAndSwap(false, true) {
		close(p.reached)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*crossSpaceFieldClaimPause) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
