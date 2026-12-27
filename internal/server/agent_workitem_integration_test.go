package server_test

import (
	"database/sql"
	"net/http"
	"slices"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAgentWorkItemEventsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "director"}
	owner := definitionActorForAPITest(t, admin)
	actor := workItemActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "Agent work")
	must(t, err)
	member, err := world.Identity.CreateTenantMember(ctx, actor.Subject, "create-artist", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindAgent, Name: "Artist",
	})
	must(t, err)
	const viewer = "zhou"
	for _, id := range []string{viewer, "chen", member.ID} {
		_, err = world.Definition.SetSpaceMember(ctx, owner, space.ID, id, "member")
		must(t, err)
	}
	group, err := world.Definition.CreateSpaceUserGroup(ctx, owner, space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "Reviewers", MemberIDs: []string{viewer},
	})
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, owner,
		configmodel.CreateProjectInput{SpaceID: space.ID, Name: "Film"}, configmodel.ProjectDefinition{
			Revision: 1, Types: []configmodel.ProjectWorkItemType{
				{ID: "shot", Key: "shot", Name: "Shot"},
				{ID: "task", Key: "task", Name: "Task", IsTask: true},
				{ID: "limited", Key: "limited", Name: "Restricted shot", ReadGroupIDs: []string{group.ID}},
			},
		})
	must(t, err)
	for _, id := range []string{viewer, "chen", member.ID} {
		_, err = world.Definition.SetProjectMember(ctx, owner, project.ID, id, "editor")
		must(t, err)
	}
	manager := platformdb.NewTxManager(db)
	svc := agent.NewService(manager)
	cmd := agentbiz.Command{Subject: actor.Subject, RequestID: "agent-work", IdempotencyKey: "issue"}
	issued, err := svc.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "Runner"})
	must(t, err)
	cmd.IdempotencyKey = "publish"
	_, err = svc.Publish(ctx, cmd, member.ID, agentbiz.ConfigInput{
		Enabled: true, RuntimeID: issued.ID, Profile: "assistant", Model: "studio", Instructions: "Prepare shot notes.",
		MCP: agentbiz.MCPConfig{Tools: []string{"record_read", "comment_add"}},
	})
	must(t, err)
	create := func(kind, title, key string, ids ...string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, AssigneeIDs: ids,
		}, key)
		must(t, err)
		return record
	}
	assign := func(record workitemmodel.Record, ids ...string) workitemmodel.Record {
		t.Helper()
		updated, err := world.WorkItems.UpdateRecord(ctx, actor, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, AssigneeIDs: ids,
		})
		must(t, err)
		return updated
	}
	runs := func(recordID string, statuses ...string) []agentbiz.Run {
		t.Helper()
		page, err := svc.ListRuns(ctx, actor.Subject, project.ID, agentbiz.RunFilter{RecordID: recordID})
		must(t, err)
		if len(page.Items) != len(statuses) || page.NextCursor != "" {
			t.Fatalf("got %+v, want %v", page, statuses)
		}
		for i, r := range page.Items {
			if r.Status != statuses[i] || r.SourceEventID == "" || r.AgentID != member.ID || r.TriggeredBy != admin.MemberID ||
				r.ConfigVersion != 1 || r.Instruction != "" || r.Attempt != 0 || r.LastSeq == 0 {
				t.Fatalf("run %+v, want %s", r, statuses[i])
			}
			if r.Status == "failed" && (r.Reason != "trigger_denied" || r.EndedAt == nil) {
				t.Fatalf("denial was not terminal: %+v", r)
			}
			var eventType string
			must(t, db.QueryRowContext(ctx, `SELECT event_type FROM audit_events
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND resource_id=$4`,
				admin.TenantID, project.ID, r.SourceEventID, recordID).Scan(&eventType))
			switch eventType {
			case "work_item.created", "work_item.assignees_changed":
				if r.TriggerKind != "assignment" || r.Mode != "execute" || r.SourceCommentID != "" {
					t.Fatalf("assignment: %+v", r)
				}
			case "work_item.comment_mentioned":
				if r.TriggerKind != "mention" || r.Mode != "consult" || r.SourceCommentID == "" || r.CommentRevision < 1 {
					t.Fatalf("mention: %+v", r)
				}
			default:
				t.Fatal(eventType)
			}
		}
		return page.Items
	}

	task := create("task", "Breakdown", "create-task", member.ID)
	if retry := create("task", "Breakdown", "create-task", member.ID); retry.ID != task.ID {
		t.Fatal("create replay returned a new task")
	}
	assigned := runs(task.ID, "queued")[0]
	// Re-delivery of the same internal event cannot create a second run.
	must(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return agent.NewService(nil).ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{
			TenantID: admin.TenantID, ProjectID: project.ID, RecordID: task.ID, EventID: assigned.SourceEventID,
			Kind: "assignment", TriggeredBy: admin.MemberID, Added: []string{member.ID},
		})
	}))
	runs(task.ID, "queued")
	must(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return agent.NewService(nil).ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{
			TenantID: admin.TenantID, ProjectID: project.ID, RecordID: task.ID, EventID: "agent-write",
			Kind: "assignment", TriggeredBy: member.ID, Added: []string{member.ID},
		})
	}))
	runs(task.ID, "queued")
	task = assign(task, viewer)
	runs(task.ID, "cancelled")
	task = assign(task, viewer, member.ID)
	if len(task.AssigneeIDs) != 2 || !slices.Contains(task.AssigneeIDs, member.ID) {
		t.Fatal("refused multi-assignee request changed the human's assignment")
	}
	runs(task.ID, "failed", "cancelled")
	task = assign(task, member.ID)
	runs(task.ID, "failed", "cancelled") // not a newly added member
	task = assign(task, viewer)
	task = assign(task, member.ID)
	runs(task.ID, "queued", "failed", "cancelled")

	shot := create("shot", "Scene", "")
	const body = "Private note @Artist"
	commentInput := workitemmodel.CreateRecordCommentInput{Body: body}
	comment, err := world.WorkItems.CreateRecordComment(ctx, actor, project.ID, shot.ID, commentInput, "create-comment")
	must(t, err)
	runs(shot.ID) // plain text never starts a consultation
	edit := func(text string, ids []string) {
		t.Helper()
		comment, err = world.WorkItems.UpdateRecordComment(ctx, actor, project.ID, shot.ID, comment.ID,
			workitemmodel.UpdateRecordCommentInput{Body: text, Revision: comment.Revision, MentionMemberIDs: ids})
		must(t, err)
	}
	edit(body, []string{member.ID})
	first := runs(shot.ID, "queued")[0]
	if first.SourceCommentID != comment.ID || first.CommentRevision != 2 {
		t.Fatalf("wrong comment source: %+v", first)
	}
	edit("reworded", nil)
	edit("reworded", []string{member.ID, viewer})
	runs(shot.ID, "queued")
	edit(body, []string{viewer})
	runs(shot.ID, "cancelled")
	edit(body, []string{member.ID})
	second := runs(shot.ID, "queued", "cancelled")[0]
	if second.ID == first.ID || second.CommentRevision != comment.Revision {
		t.Fatalf("re-mention used an earlier revision: %+v", second)
	}
	must(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := agent.NewService(nil).ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{
			TenantID: admin.TenantID, ProjectID: project.ID, RecordID: shot.ID, EventID: "late-withdrawal",
			Kind: "mention", CommentID: comment.ID, CommentRevision: comment.Revision - 1, Removed: []string{member.ID},
		}); err != nil {
			return err
		}
		return agent.NewService(nil).ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{
			TenantID: admin.TenantID, ProjectID: project.ID, RecordID: shot.ID, EventID: "new-envelope-id",
			Kind: "mention", TriggeredBy: admin.MemberID, CommentID: comment.ID, CommentRevision: comment.Revision,
			Added: []string{member.ID},
		})
	}))
	runs(shot.ID, "queued", "cancelled")
	must(t, world.WorkItems.DeleteRecordComment(ctx, actor, project.ID, shot.ID, comment.ID, comment.Revision))
	runs(shot.ID, "cancelled", "cancelled")

	limited := create("limited", "Restricted", "", member.ID)
	runs(limited.ID, "failed")
	if !slices.Equal(limited.AssigneeIDs, []string{member.ID}) {
		t.Fatal("refused assignment changed the work item")
	}
	_, err = world.WorkItems.CreateRecordComment(ctx, actor, project.ID, limited.ID, workitemmodel.CreateRecordCommentInput{
		Body: body, MentionMemberIDs: []string{member.ID, "chen"},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_mentions")
	runs(limited.ID, "failed")
	commentInput.MentionMemberIDs = []string{member.ID, viewer}
	private, err := world.WorkItems.CreateRecordComment(ctx, actor, project.ID, limited.ID, commentInput, "limited-comment")
	must(t, err)
	replay, err := world.WorkItems.CreateRecordComment(ctx, actor, project.ID, limited.ID, commentInput, "limited-comment")
	must(t, err)
	refusal := runs(limited.ID, "failed", "failed")[0]
	if replay.ID != private.ID || !slices.Contains(private.MentionMemberIDs, member.ID) || refusal.SourceCommentID != private.ID {
		t.Fatalf("missing or duplicated refused mention: %+v, %+v", private, refusal)
	}
	var notifications int
	var onlyViewer bool
	must(t, db.QueryRowContext(ctx, `SELECT count(*),bool_and(recipient_member_id=$4)
		FROM member_comment_mention_notifications WHERE tenant_id=$1 AND project_id=$2 AND comment_id=$3`,
		admin.TenantID, project.ID, private.ID, viewer).Scan(&notifications, &onlyViewer))
	if notifications != 1 || !onlyViewer {
		t.Fatal("mention delivered to an unauthorized target or lost the eligible human's notice")
	}
	assistant := workItemActorForAPITest(t, testworld.Actor{TenantID: admin.TenantID, MemberID: member.ID})
	_, err = world.WorkItems.Record(ctx, assistant, project.ID, limited.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.RecordComment(ctx, assistant, project.ID, limited.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	var copied int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM agent_runs r JOIN agent_run_activities a
		ON (r.tenant_id,r.project_id,r.id)=(a.tenant_id,a.project_id,a.run_id)
		WHERE r.project_id=$1 AND (position($2 in row_to_json(r)::text)>0 OR position($2 in a.payload::text)>0)`, project.ID, body).Scan(&copied))
	if copied != 0 {
		t.Fatal("run or activity copied the private comment")
	}
	// A failure after the run insert must roll back both work item and run.
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_agent_notice CHECK (kind <> 'comment_mention') NOT VALID`)
	must(t, err)
	if _, err = world.WorkItems.CreateRecordComment(ctx, actor, project.ID, shot.ID, commentInput, "retry"); err == nil {
		t.Fatal("rejected notification did not roll back the originating transaction")
	}
	runs(shot.ID, "cancelled", "cancelled")
	page, err := world.WorkItems.RecordComments(ctx, actor, project.ID, shot.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatal("comment survived rollback")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_agent_notice`)
	must(t, err)
	_, err = world.WorkItems.CreateRecordComment(ctx, actor, project.ID, shot.ID, commentInput, "retry")
	must(t, err)
	runs(shot.ID, "queued", "cancelled", "cancelled")
	_, err = db.ExecContext(ctx, `ALTER TABLE agent_run_activities ADD CONSTRAINT reject_agent_activity CHECK (false) NOT VALID`)
	must(t, err)
	if _, err = world.WorkItems.UpdateRecord(ctx, actor, project.ID, shot.ID, workitemtx.UpdateRecordTxInput{
		Revision: shot.Revision, AssigneeIDs: []string{member.ID},
	}); err == nil {
		t.Fatal("activity failure did not abort assignment")
	}
	stored, err := world.WorkItems.Record(ctx, actor, project.ID, shot.ID)
	must(t, err)
	if len(stored.AssigneeIDs) != 0 || stored.Revision != shot.Revision {
		t.Fatalf("failed agent trigger leaked assignment: %+v", stored)
	}
	runs(shot.ID, "queued", "cancelled", "cancelled")
}
