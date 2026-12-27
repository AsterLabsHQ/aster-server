package planning_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkTimeEntriesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	author := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "工时验证空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	alternate := config.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "other-flow", "other-flow", "另一个流程"
	config.Workflows = append(config.Workflows, alternate)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alternate.ID)
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "regular-task", Key: "regular-task", Name: "子任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "工时项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, member := range []testworld.Actor{author, peer} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "制作交付",
		RoleAssignments: map[string][]string{"lead": {author.MemberID}, "developer": {peer.MemberID}, "qa": {peer.MemberID}}}, "")
	must(t, err)
	child, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "regular-task", Title: "资料核对", OwnerID: item.ID}, "")
	must(t, err)
	input := planningfixture.CreateWorkTimeEntryInput{NodeID: "intake", WorkDate: "2026-12-03", Minutes: 75, Description: "  核对交付材料  "}
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(peer), peer.RequestID, project.ID, item.ID, input, "unassigned")
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(viewer), viewer.RequestID, project.ID, item.ID, input, "viewer")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_idempotency_key")

	type submission struct {
		value planningfixture.WorkTimeEntry
		err   error
	}
	results := make(chan submission, 2)
	for range 2 {
		go func() {
			value, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, input, "retry-first")
			results <- submission{value: value, err: err}
		}()
	}
	first, replay := <-results, <-results
	must(t, first.err)
	must(t, replay.err)
	entry := first.value
	if _, err := uuid.Parse(entry.ID); err != nil || entry.ID != replay.value.ID || entry.RecordID != item.ID ||
		entry.MemberID != author.MemberID || entry.ProjectID != project.ID || entry.NodeID != "intake" ||
		entry.WorkflowID != "delivery-flow" || entry.WorkflowConfigRevision < 1 || entry.WorkflowEpoch != 0 ||
		entry.Revision != 1 || entry.WorkDate != input.WorkDate || entry.Minutes != 75 || entry.Description != "核对交付材料" ||
		entry.CreatedAt.IsZero() || !entry.UpdatedAt.Equal(entry.CreatedAt) {
		t.Fatalf("unexpected pinned entry or replay: %+v / %+v", entry, replay.value)
	}
	request := input
	request.Minutes = 76
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, request, "retry-first")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	request.NodeID = ""
	taskEntry, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, child.ID, request, "child-entry")
	must(t, err)
	if taskEntry.RecordID != child.ID || taskEntry.NodeID != "" || taskEntry.WorkflowConfigRevision != 0 {
		t.Fatalf("child entry was incorrectly pinned to a workflow node: %+v", taskEntry)
	}
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, child.ID, request, "retry-first")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	plain, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, request, "second-on-same-day")
	must(t, err)
	if plain.ID == entry.ID || plain.NodeID != "" {
		t.Fatalf("a second actual-time entry was merged into the first: %+v", plain)
	}

	list := func(actor testworld.Actor, recordID string, input planningfixture.WorkTimeEntryListInput) planningfixture.WorkTimeEntryPage {
		t.Helper()
		page, err := repo.Planning.ListWorkTimeEntries(ctx, testSubject(actor), project.ID, recordID, input)
		must(t, err)
		return page
	}
	for _, member := range []testworld.Actor{peer, admin, viewer} {
		if entries := list(member, item.ID, planningfixture.WorkTimeEntryListInput{}).Items; entries == nil || len(entries) != 0 {
			t.Fatalf("private entries leaked to %s: %+v", member.MemberID, entries)
		}
		_, err = repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(member), member.RequestID, project.ID, item.ID, entry.ID, planningfixture.UpdateWorkTimeEntryInput{
			Revision: 1, WorkDate: input.WorkDate, Minutes: 90,
		})
		if member.MemberID == viewer.MemberID {
			requireDomainError(t, err, http.StatusForbidden, "project_read_only")
		} else {
			requireDomainError(t, err, http.StatusNotFound, "work_time_entry_not_found")
		}
	}
	query := planningfixture.WorkTimeEntryListInput{StartDate: input.WorkDate, EndDate: input.WorkDate, Limit: 1}
	page := list(author, item.ID, query)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected one row and a cursor: %+v", page)
	}
	query.Cursor = page.NextCursor
	next := list(author, item.ID, query)
	if len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID || next.NextCursor != "" {
		t.Fatalf("same-date keyset repeated or omitted an entry: %+v / %+v", page, next)
	}
	_, err = repo.Planning.ListWorkTimeEntries(ctx, testSubject(author), project.ID, child.ID, query)
	requireStatus(t, err, http.StatusBadRequest)
	_, err = repo.Planning.ListWorkTimeEntries(ctx, testSubject(peer), project.ID, item.ID, query)
	requireStatus(t, err, http.StatusBadRequest)
	query.StartDate = "2026-12-01"
	_, err = repo.Planning.ListWorkTimeEntries(ctx, testSubject(author), project.ID, item.ID, query)
	requireStatus(t, err, http.StatusBadRequest)

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		RoleAssignments: map[string][]string{"lead": {peer.MemberID}, "developer": {author.MemberID}, "qa": {peer.MemberID}}})
	must(t, err)
	prior, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, input, "retry-first")
	must(t, err)
	if prior.ID != entry.ID {
		t.Fatalf("reassignment changed original replay: %+v", prior)
	}
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, input, "new-after-removal")
	requireStatus(t, err, http.StatusNotFound)
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID), TargetWorkflowID: alternate.ID}}}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration)
	must(t, err)
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration, preview.PreviewHash)
	must(t, err)
	currentEntry, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(peer), peer.RequestID, project.ID, item.ID, input, "new-workflow")
	must(t, err)
	if currentEntry.WorkflowID != alternate.ID || currentEntry.WorkflowEpoch <= entry.WorkflowEpoch {
		t.Fatalf("flow migration did not create a fresh node pin: %+v", currentEntry)
	}
	change := planningfixture.UpdateWorkTimeEntryInput{Revision: entry.Revision, WorkDate: "2026-12-04", Minutes: 80, Description: "按记录更正"}
	corrected, err := repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, entry.ID, change)
	must(t, err)
	if corrected.WorkflowID != entry.WorkflowID || corrected.WorkflowEpoch != entry.WorkflowEpoch || corrected.NodeID != entry.NodeID ||
		corrected.Minutes != change.Minutes || corrected.WorkDate != change.WorkDate || corrected.Revision != 2 || !corrected.CreatedAt.Equal(entry.CreatedAt) {
		t.Fatalf("correction did not retain the original node pin: %+v", corrected)
	}
	_, err = repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, entry.ID, change)
	requireDomainError(t, err, http.StatusConflict, "stale_work_time_entry_revision")
	change.Revision = corrected.Revision
	unchanged, err := repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, entry.ID, change)
	must(t, err)
	if unchanged.Revision != corrected.Revision || !unchanged.UpdatedAt.Equal(corrected.UpdatedAt) {
		t.Fatalf("an unchanged edit advanced the revision: %+v", unchanged)
	}
	voided, err := repo.Planning.VoidWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, entry.ID, corrected.Revision)
	must(t, err)
	if voided.Revision != 3 || voided.VoidedAt == nil || !voided.UpdatedAt.Equal(*voided.VoidedAt) {
		t.Fatalf("voiding did not preserve an auditable tombstone: %+v", voided)
	}
	if got := list(author, item.ID, planningfixture.WorkTimeEntryListInput{}).Items; len(got) != 1 || got[0].ID != plain.ID {
		t.Fatalf("void or peer entries entered the list: %+v", got)
	}
	prior, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, input, "retry-first")
	must(t, err)
	if prior.Revision != 1 || prior.VoidedAt != nil || prior.ID != entry.ID {
		t.Fatalf("same create key did not return the immutable original receipt: %+v", prior)
	}

	var outbox, audit, leaked int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE customer_visible OR customer_payload IS NOT NULL
		OR payload->'data' <> jsonb_build_object('workItemId', $3::text)) FROM event_outbox
		WHERE (tenant_id,project_id,payload#>>'{resource,id}')=($1,$2,$4)`, admin.TenantID, project.ID, item.ID, entry.ID).Scan(&outbox, &leaked))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_type,resource_id)=($1,$2,'work_time_entry',$3)`, admin.TenantID, project.ID, entry.ID).Scan(&audit))
	if outbox != 3 || audit != 3 || leaked != 0 {
		t.Fatalf("expected one private event per committed revision, outbox=%d audit=%d leaked=%d", outbox, audit, leaked)
	}
	_, err = db.ExecContext(ctx, `UPDATE work_time_entries SET workflow_id='nonexistent-flow'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, entry.ID)
	if err == nil {
		t.Fatal("database accepted a node entry pinned to an unknown published flow")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT time_entry_audit_failure_test
		CHECK (event_type <> 'work_time_entry.created' OR request_id <> 'reject-time-entry-audit') NOT VALID`)
	must(t, err)
	failing := author
	failing.RequestID = "reject-time-entry-audit"
	if _, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(failing), failing.RequestID, project.ID, child.ID, request, "retry-after-rollback"); err == nil ||
		!strings.Contains(err.Error(), "time_entry_audit_failure_test") {
		t.Fatalf("expected forced audit failure, got %v", err)
	}
	if got := list(author, child.ID, planningfixture.WorkTimeEntryListInput{}).Items; len(got) != 1 || got[0].ID != taskEntry.ID {
		t.Fatalf("failed audit left an unreported time entry: %+v", got)
	}
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, child.ID, request, "retry-after-rollback")
	must(t, err)
	nextDraft := readProjectDefinition(t, repo, admin, project.ID)
	for i, kind := range nextDraft.Types {
		if kind.ID == "regular-task" {
			nextDraft.Types[i].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
		}
	}
	nextRelease := publishPlanTemplate(t, repo, admin, space.ID, nextDraft)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, projectConfig.Revision, *nextRelease.Definition)
	must(t, err)
	_, err = repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, child.ID, request, "child-entry")
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, child.ID, taskEntry.ID, taskEntry.Revision)
	requireStatus(t, err, http.StatusForbidden)
	for _, about := range []workitemmodel.Record{child, item} {
		_, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, about.ID)
		must(t, err)
		_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, about.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, about.ID), true)
		must(t, err)
	}
	if got := list(author, item.ID, planningfixture.WorkTimeEntryListInput{}).Items; len(got) != 1 || got[0].ID != plain.ID {
		t.Fatalf("archive destroyed access to personal history: %+v", got)
	}
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, testSubject(author), author.RequestID, project.ID, item.ID, plain.ID, plain.Revision)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
