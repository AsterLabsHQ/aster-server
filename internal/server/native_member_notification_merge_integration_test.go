package server_test

import (
	"bytes"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestMemberNotificationMergeSerializesAndKeepsReceiptsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project := notificationMergeProject(t, repo, admin, "关注通知合并", projectfixture.BatchWorkflowMigrationDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, follower.MemberID, "viewer")
	must(t, err)
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "并行评论"}, "")
	must(t, err)
	must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", true))

	start := make(chan struct{})
	done := make(chan error, 2)
	for _, body := range []string{"第一个并行评论", "第二个并行评论"} {
		go func() {
			<-start
			_, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: body}, "")
			done <- err
		}()
	}
	close(start)
	for range cap(done) {
		must(t, <-done)
	}

	type header struct {
		id, latestSource string
		first, latest    time.Time
		count            int
	}
	projection := `SELECT id,latest_source_id,created_at,latest_at,merge_count FROM member_notifications
		WHERE (tenant_id,recipient_member_id,kind)=($1,$2,'followed_work_item') ORDER BY latest_at DESC,id DESC`
	newest := func() header {
		t.Helper()
		var result header
		must(t, db.QueryRowContext(ctx, projection+` LIMIT 1`, admin.TenantID, follower.MemberID).
			Scan(&result.id, &result.latestSource, &result.first, &result.latest, &result.count))
		return result
	}
	var headerCount, receiptCount int
	counts := func() {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM member_notifications WHERE (tenant_id,recipient_member_id,kind)=($1,$3,'followed_work_item')),
			(SELECT count(*) FROM member_follower_notifications WHERE (tenant_id,project_id,recipient_member_id)=($1,$2,$3))`,
			admin.TenantID, project.ID, follower.MemberID).Scan(&headerCount, &receiptCount))
	}
	merged := newest()
	counts()
	var lastEvent string
	must(t, db.QueryRowContext(ctx, `SELECT receipt.event_id FROM member_follower_notifications receipt
		JOIN event_outbox event ON event.event_id=receipt.event_id
		WHERE (receipt.tenant_id,receipt.project_id,receipt.record_id,receipt.recipient_member_id)=($1,$2,$3,$4)
		ORDER BY event.position DESC LIMIT 1`, admin.TenantID, project.ID, item.ID, follower.MemberID).Scan(&lastEvent))
	if headerCount != 1 || receiptCount != 2 || merged.count != 2 || merged.latestSource != lastEvent || !merged.latest.After(merged.first) {
		t.Fatalf("concurrent inserts did not produce one latest header and two immutable receipts: headers=%d receipts=%d newest=%+v",
			headerCount, receiptCount, merged)
	}

	marked, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(follower), merged.id, merged.count)
	must(t, err)
	if marked.ReadAt == nil {
		t.Fatal("merged notification was not marked read")
	}
	comment := func(body string) {
		t.Helper()
		_, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: body}, "")
		must(t, err)
	}
	comment("已读后重新生成")
	postRead := newest()
	counts()
	if headerCount != 2 || receiptCount != 3 || postRead.count != 1 || postRead.id == merged.id {
		t.Fatalf("notification after a read was reused: headers=%d receipts=%d newest=%+v", headerCount, receiptCount, postRead)
	}
	var future time.Time
	must(t, db.QueryRowContext(ctx, `UPDATE member_notifications SET latest_at=statement_timestamp()+interval '1 minute'
		WHERE (tenant_id,id)=($1,$2) RETURNING latest_at`, admin.TenantID, postRead.id).Scan(&future))
	comment("较早的来源在窗口内到达")
	outOfOrder := newest()
	counts()
	if headerCount != 2 || receiptCount != 4 || outOfOrder.count != 2 || outOfOrder.id != postRead.id ||
		outOfOrder.latestSource != postRead.latestSource || !outOfOrder.latest.Equal(future) {
		t.Fatalf("out-of-order receipt replaced newer content or created another header: headers=%d receipts=%d newest=%+v",
			headerCount, receiptCount, outOfOrder)
	}
	_, err = db.ExecContext(ctx, `UPDATE member_notifications
		SET created_at=statement_timestamp()-interval '11 minutes',latest_at=statement_timestamp()-interval '11 minutes'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, postRead.id)
	must(t, err)
	comment("合并窗口外重新生成")
	expired := newest()
	counts()
	if headerCount != 3 || receiptCount != 5 || expired.count != 1 || expired.id == postRead.id {
		t.Fatalf("notification outside the 10-minute window was merged: headers=%d receipts=%d newest=%+v", headerCount, receiptCount, expired)
	}
	_, err = db.ExecContext(ctx, `UPDATE member_notifications SET latest_at=statement_timestamp()+interval '11 minutes'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, expired.id)
	must(t, err)
	comment("过远的未来通知也不合并")
	counts()
	if headerCount != 4 || receiptCount != 6 {
		t.Fatalf("notification with a future timestamp outside the window was merged: headers=%d receipts=%d", headerCount, receiptCount)
	}
}

func TestMemberNotificationMergeSeparatesNodeScopesAndKeepsSeedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	for i := range definition.Workflows[0].NodeFlow.Nodes {
		node := &definition.Workflows[0].NodeFlow.Nodes[i]
		node.AssigneeMode, node.RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
	}
	project := notificationMergeProject(t, repo, admin, "按节点合并", definition)
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, follower.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, owner.MemberID, "editor")
	must(t, err)
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "节点负责人"}, "")
	must(t, err)
	must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", true))

	assignNode := func(node string, members ...string) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, node, workitemmodel.SetRecordNodeAssigneesInput{
			Revision: automationNodeAssigneeRevision(t, repo, admin, project.ID, item.ID, node), MemberIDs: members,
		})
		must(t, err)
		return result
	}
	intakeHeader := func() (id string, seed []byte, count int) {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT h.id,h.action_seed,h.merge_count FROM member_notifications h
			JOIN member_follower_notifications r ON (r.tenant_id,r.notification_id,r.event_id)=(h.tenant_id,h.id,h.latest_source_id)
			WHERE (r.tenant_id,r.project_id,r.record_id,r.recipient_member_id,r.source_node_id)=($1,$2,$3,$4,'intake')`,
			admin.TenantID, project.ID, item.ID, follower.MemberID).Scan(&id, &seed, &count))
		return
	}
	assignNode("intake", admin.MemberID)
	id, seed, count := intakeHeader()
	if len(seed) != 32 || count != 1 {
		t.Fatalf("first node-linked header did not have its own random action seed: bytes=%d count=%d", len(seed), count)
	}
	flow := assignNode("intake", owner.MemberID)
	reusedID, reusedSeed, mergedCount := intakeHeader()
	if reusedID != id || !bytes.Equal(seed, reusedSeed) || mergedCount != 2 {
		t.Fatalf("node header lost its identity or seed on merge: id=%s count=%d", reusedID, mergedCount)
	}
	intake := requireNodeState(t, flow, "intake", "active")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, owner, project.ID, item.ID, "intake"), Attempt: intake.Attempt, Action: "confirm",
	})
	must(t, err)
	assignNode("review", owner.MemberID)
	_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: "普通工作项通知"}, "")
	must(t, err)

	var seeded, distinctNodes, separateRecord int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE octet_length(h.action_seed)=32),
		count(DISTINCT r.source_node_id),count(*) FILTER (WHERE h.action_seed IS NULL AND r.source_node_id IS NULL)
		FROM member_notifications h JOIN member_follower_notifications r
			ON (r.tenant_id,r.notification_id,r.event_id)=(h.tenant_id,h.id,h.latest_source_id)
		WHERE (r.tenant_id,r.project_id,r.record_id,r.recipient_member_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, item.ID, follower.MemberID).Scan(&seeded, &distinctNodes, &separateRecord))
	if seeded != 2 || distinctNodes != 2 || separateRecord != 1 {
		t.Fatalf("merge combined distinct nodes or a work-item source: seeds=%d nodes=%d workItem=%d", seeded, distinctNodes, separateRecord)
	}
}

func TestMemberNotificationMergeKeepsAutomationRuleIdentityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	recipient := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project := notificationMergeProject(t, repo, admin, "按规则合并", projectfixture.BatchWorkflowMigrationDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, recipient.MemberID, "viewer")
	must(t, err)
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "规则合并范围"}, "")
	must(t, err)
	credential := installStatusAutomationApp(t, repo, admin, project)
	save := func(id, title string, revision int64) {
		t.Helper()
		_, err := repo.Automation.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, id, automationmodel.AutomationRuleInput{
			ExpectedRevision: revision, InstallationID: credential.Installation.ID, Enabled: true, Name: title,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue"},
			Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
				Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "members", MemberIDs: []string{recipient.MemberID}}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: title}}},
		})
		must(t, err)
	}
	update := func(title string) {
		t.Helper()
		var err error
		item, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &title})
		must(t, err)
		drainNativeNotificationAutomation(t, ctx, repo.Automation)
	}
	save("first", "第一次规则", 0)
	update("第一次修改")
	save("first", "同规则第二版", 1)
	save("second", "独立规则", 0)
	update("第二次修改")

	var headerCount, receiptCount, maxMergeCount int
	var latestTitle string
	must(t, db.QueryRowContext(ctx, `SELECT count(DISTINCT h.id),count(*),max(h.merge_count),
		max(receipt.notification_template->>'title') FILTER (WHERE run.rule_id='first' AND receipt.run_id=h.latest_source_id)
		FROM member_notifications h JOIN member_automation_notifications receipt ON (receipt.tenant_id,receipt.notification_id)=(h.tenant_id,h.id)
		JOIN automation_runs run ON (run.tenant_id,run.project_id,run.id)=(receipt.tenant_id,receipt.project_id,receipt.run_id)
		WHERE (receipt.tenant_id,receipt.project_id,run.source_record_id,receipt.recipient_member_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, item.ID, recipient.MemberID).Scan(&headerCount, &receiptCount, &maxMergeCount, &latestTitle))
	if headerCount != 2 || receiptCount != 3 || maxMergeCount != 2 || latestTitle != "同规则第二版" {
		t.Fatalf("rule revision or separate rule was grouped incorrectly: headers=%d receipts=%d count=%d latest=%q",
			headerCount, receiptCount, maxMergeCount, latestTitle)
	}
}

func notificationMergeProject(t *testing.T, repo *projectfixture.World, admin testworld.Actor, name string, definition configmodel.ProjectDefinition) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
	must(t, err)
	return project
}
