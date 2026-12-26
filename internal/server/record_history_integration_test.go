package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "工作项动态验证", TemplateID: "software"})
	must(t, err)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "history-viewer"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "history-editor"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	const originalTitle = "private history title before"
	const changedTitle = "private history title after"
	const beforeValue = `"private history field before"`
	const afterValue = `"private history field after"`
	item, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: originalTitle, Values: map[string]json.RawMessage{
			"requirement_acceptance": json.RawMessage(beforeValue), "requirement_priority": json.RawMessage(`"high"`),
		},
	}, "history-create")
	must(t, err)
	created, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(created.Items) != 1 || created.Items[0].Type != "work_item.created" ||
		created.Items[0].Actor.ID != admin.MemberID || created.Items[0].Actor.Name == "" || created.Items[0].OccurredAt.IsZero() ||
		len(created.Items[0].Changes) != 3 {
		t.Fatalf("unexpected creation history: %+v", created.Items)
	}
	body, err := json.Marshal(created.Items[0])
	must(t, err)
	var exposed map[string]json.RawMessage
	must(t, json.Unmarshal(body, &exposed))
	if _, present := exposed["revision"]; present {
		t.Fatalf("history exposed the internal record revision: %s", body)
	}
	assertHistoryChange(t, created.Items[0].Changes[0], "title", "", "null", `"`+originalTitle+`"`)
	assertHistoryChange(t, created.Items[0].Changes[1], "value", "requirement_acceptance", "null", beforeValue)
	assertHistoryChange(t, created.Items[0].Changes[2], "value", "requirement_priority", "null", `"high"`)

	target, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "关联缺陷"}, "")
	must(t, err)
	status, title := "review", changedTitle
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, Title: &title, Status: &status, AssigneeIDs: []string{viewer.MemberID},
		Schedule: &workitemmodel.Schedule{StartDate: "2026-12-15"},
		Values: map[string]json.RawMessage{
			"requirement_acceptance": json.RawMessage(afterValue), "requirement_priority": json.RawMessage("null"),
		},
	})
	must(t, err)
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID))
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, testworld.Actor{TenantID: "other-tenant", MemberID: viewer.MemberID}), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, "missing-work-item", workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	link := workitemmodel.Link{SourceID: item.ID, TargetID: target.ID, RelationID: "requirement_bug"}
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, link)
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, link)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID), true)
	must(t, err)
	archivePage, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(archivePage.Items) != 1 || archivePage.Items[0].Type != "work_item.archived" ||
		!strings.Contains(string(archivePage.Items[0].Data), `"archivedAt"`) || archivePage.NextCursor == "" {
		t.Fatalf("archived work item history is missing lifecycle details: %+v", archivePage)
	}
	requireDomainError(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, link), http.StatusConflict, "record_link_archived")
	missingTarget, err := uuid.NewV7()
	must(t, err)
	absent := link
	absent.TargetID = missingTarget.String()
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, absent))
	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID), false)
	must(t, err)
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, link))
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, link))

	// Legacy audit has metadata only and can exist after an outbox event has expired.
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details,occurred_at)
		VALUES ('history-legacy-updated',$1,$2,$3,'legacy','work_item.updated','work_item',$4,1,
		'{"titleChanged":true,"fieldIds":["requirement_acceptance"]}', '2025-03-01 00:00:00+00'),
		('history-legacy-link',$1,$2,$3,'legacy','work_item.linked','record_link','legacy-link',NULL,
		jsonb_build_object('sourceId',$4::text,'targetId',$5::text,'relationId','requirement_bug'),'2025-03-01 00:00:00+00')`,
		admin.TenantID, project.ID, admin.MemberID, item.ID, target.ID)
	must(t, err)
	all, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(all.Items) != 11 || all.NextCursor != "" || all.Items[len(all.Items)-2].ID != "history-legacy-updated" ||
		all.Items[len(all.Items)-1].ID != "history-legacy-link" || len(all.Items[len(all.Items)-2].Changes) != 0 {
		t.Fatalf("unexpected legacy or live audit projection: %+v", all)
	}
	var linkedID, unlinkedID string
	for _, event := range all.Items {
		if event.Type == "work_item.updated" && event.ID != "history-legacy-updated" {
			if event.Actor.ID != editor.MemberID || event.Actor.Name == "" || len(event.Changes) != 3 {
				t.Fatalf("failed to read edit by former project member: %+v", event)
			}
			assertHistoryChange(t, event.Changes[0], "title", "", `"`+originalTitle+`"`, `"`+changedTitle+`"`)
			assertHistoryChange(t, event.Changes[1], "value", "requirement_acceptance", beforeValue, afterValue)
			assertHistoryChange(t, event.Changes[2], "value", "requirement_priority", `"high"`, "null")
		}
		switch event.Type {
		case "work_item.linked":
			if event.ID != "history-legacy-link" {
				linkedID = event.ID
			}
		case "work_item.unlinked":
			unlinkedID = event.ID
		case "work_item.restored":
			if !strings.Contains(string(event.Data), `"previousArchivedAt"`) {
				t.Fatalf("restore metadata missing: %+v", event)
			}
		case "work_item.assignees_changed", "work_item.schedule_changed", "work_item.status_changed":
			if len(event.Changes) != 0 || event.Actor.ID != editor.MemberID {
				t.Fatalf("wrong change metadata: %+v", event)
			}
		}
	}
	targetHistory, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, target.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if linkedID == "" || unlinkedID == "" || len(targetHistory.Items) != 4 ||
		targetHistory.Items[0].ID != unlinkedID || targetHistory.Items[1].ID != linkedID || targetHistory.Items[3].ID != "history-legacy-link" {
		t.Fatalf("link histories do not project the same event IDs to both endpoints: %+v", targetHistory.Items)
	}

	var pagedIDs, allIDs []string
	for _, event := range all.Items {
		allIDs = append(allIDs, event.ID)
	}
	query := workitemmodel.RecordPageQuery{Limit: 1}
	for range len(all.Items) {
		page, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, query)
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("missing history page: %+v", page)
		}
		pagedIDs = append(pagedIDs, page.Items[0].ID)
		query.Cursor = page.NextCursor
	}
	if !slices.Equal(allIDs, pagedIDs) || query.Cursor != "" {
		t.Fatalf("history cursor lost or repeated IDs: all=%v paged=%v", allIDs, pagedIDs)
	}
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, target.ID, workitemmodel.RecordPageQuery{Cursor: archivePage.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{Limit: 101})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_limit")

	var privateCount, leaked, metadataDrift, linkRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE a.private_changes IS NOT NULL),
		count(*) FILTER (WHERE e.payload::text LIKE '%private history%' OR a.details::text LIKE '%private history%'),
		count(*) FILTER (WHERE e.payload->'data' IS DISTINCT FROM a.details),
		count(*) FILTER (WHERE e.event_type IN ('work_item.linked','work_item.unlinked'))
		FROM event_outbox e JOIN audit_events a ON a.id=e.event_id WHERE e.tenant_id=$1 AND e.project_id=$2`,
		admin.TenantID, project.ID).Scan(&privateCount, &leaked, &metadataDrift, &linkRows))
	if privateCount != 3 || leaked != 0 || metadataDrift != 0 || linkRows != 2 {
		t.Fatalf("wrong audit and customer event projection: private=%d leaked=%d metadataDrift=%d links=%d", privateCount, leaked, metadataDrift, linkRows)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_history_outbox_reject_edit
		CHECK (event_type <> 'work_item.updated') NOT VALID`)
	must(t, err)
	rejectedTitle := "事务失败不得保留"
	_, updateErr := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: restored.Revision, Title: &rejectedTitle})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_history_outbox_reject_edit`)
	must(t, err)
	if updateErr == nil {
		t.Fatal("outbox constraint should reject the edit")
	}
	var savedTitle string
	var savedRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT title, revision FROM records WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
		admin.TenantID, project.ID, item.ID).Scan(&savedTitle, &savedRevision))
	retained, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if savedTitle != changedTitle || savedRevision != restored.Revision || len(retained.Items) != len(all.Items) {
		t.Fatalf("rejected outbox event left record or private audit changes: %q rev=%d audit=%d", savedTitle, savedRevision, len(retained.Items))
	}
}

func TestRecordHistoryDoesNotExposeFollowerIdentityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{
		Name: "关注隐私动态验证", TemplateID: "software",
	})
	must(t, err)
	for _, member := range []testworld.Actor{viewer, follower} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	item, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "关注动态"}, "")
	must(t, err)
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", true))
	title := "更新关注动态"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &title})
	must(t, err)
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", false))
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, follower.MemberID, true))
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, follower.MemberID, false))
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", true))
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, follower.MemberID))
	roster, err := world.WorkItems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(roster.Items) != 0 {
		t.Fatalf("a follower who lost project access remained in the roster: %+v", roster)
	}

	// Follow events must be removed before paginating, including a self-follow
	// whose actor would otherwise identify the hidden follower.
	var cursor string
	for index, eventType := range []string{"work_item.updated", "work_item.created"} {
		page, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: cursor})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Type != eventType ||
			page.Items[0].Actor.ID != admin.MemberID || (page.NextCursor != "") != (index == 0) {
			t.Fatalf("unexpected ordinary history page for %s: %+v", eventType, page)
		}
		cursor = page.NextCursor
	}

	var selfAudit, adminAudit, publicSignals int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE audit.actor_member_id=$4 AND audit.details->>'memberId'=$4),
		count(*) FILTER (WHERE audit.actor_member_id=$5 AND audit.details->>'memberId'=$4),
		count(*) FILTER (WHERE outbox.customer_visible AND outbox.customer_payload->'data'='{}'::jsonb)
		FROM audit_events audit JOIN event_outbox outbox ON outbox.event_id=audit.id
		WHERE (audit.tenant_id,audit.project_id,audit.resource_id)=($1,$2,$3)
			AND audit.event_type IN ('work_item.followed','work_item.unfollowed')`,
		admin.TenantID, project.ID, item.ID, follower.MemberID, admin.MemberID).Scan(&selfAudit, &adminAudit, &publicSignals))
	if selfAudit != 3 || adminAudit != 2 || publicSignals != 5 {
		t.Fatalf("follow events lost internal attribution or redacted public signals: self=%d admin=%d public=%d",
			selfAudit, adminAudit, publicSignals)
	}
}

func assertHistoryChange(t *testing.T, got workitemmodel.RecordHistoryChange, field, fieldID, before, after string) {
	t.Helper()
	if got.Field != field || got.FieldID != fieldID || string(got.Before) != before || string(got.After) != after {
		t.Fatalf("wrong history change for %s/%s: before %s, after %s", field, fieldID, got.Before, got.After)
	}
}

func TestQueryRecordHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "mh-admin"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "mh-editor"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "mh-viewer"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "多工作项历史验证")
	must(t, err)
	for _, member := range []testworld.Actor{editor, viewer} {
		_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member.MemberID, "member")
		must(t, err)
	}
	secretGroup, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "机密读取组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	def := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "public_note", Key: "public_note", Name: "公开备注", Kind: "text"},
			{ID: "secret_note", Key: "secret_note", Name: "机密备注", Kind: "text"},
		},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "flow", Key: "flow", Name: "默认流程", InitialStatusID: "open",
			Statuses: []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}},
		}},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "req", Key: "req", Name: "需求", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "public_note"},
					{FieldID: "secret_note", ReadGroupIDs: []string{secretGroup.ID}},
				},
			},
			{ID: "bug", Key: "bug", Name: "缺陷", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow"},
			{ID: "secret_item", Key: "secret_item", Name: "机密事项", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow", ReadGroupIDs: []string{secretGroup.ID}},
		},
		Relations: []configmodel.Relation{
			{ID: "req_bug", Name: "关联缺陷", ReverseName: "所属需求", SourceTypeID: "req", TargetTypeID: "bug"},
			{ID: "req_secret", Name: "关联机密", ReverseName: "来源需求", SourceTypeID: "req", TargetTypeID: "secret_item"},
		},
	}
	tpl := publishAPITestTemplate(t, world, admin, space.ID, def)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "多工作项动态项目", SpaceID: space.ID}, tpl)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	reqA, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "req", Title: "需求 A",
		Values: map[string]json.RawMessage{"public_note": json.RawMessage(`"pub-1"`), "secret_note": json.RawMessage(`"sec-1"`)},
	}, "")
	must(t, err)
	bugB, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "缺陷 B",
	}, "")
	must(t, err)
	hiddenC, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret_item", Title: "机密 C",
	}, "")
	must(t, err)

	// Secret-only update on reqA (hidden from viewer), plus public update by editor, comment, and links.
	reqA, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, reqA.ID, workitemtx.UpdateRecordTxInput{
		Revision: reqA.Revision, Values: map[string]json.RawMessage{"secret_note": json.RawMessage(`"sec-2"`)},
	})
	must(t, err)
	reqA, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, reqA.ID, workitemtx.UpdateRecordTxInput{
		Revision: reqA.Revision, Values: map[string]json.RawMessage{"public_note": json.RawMessage(`"pub-2"`)},
	})
	must(t, err)
	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, editor), project.ID, bugB.ID, workitemmodel.CreateRecordCommentInput{Body: "评论 B"}, "")
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{SourceID: reqA.ID, TargetID: bugB.ID, RelationID: "req_bug"})
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{SourceID: reqA.ID, TargetID: hiddenC.ID, RelationID: "req_secret"})
	must(t, err)

	collectMergedSingle := func(actor testworld.Actor, recordIDs []string) []workitemmodel.RecordHistoryQueryEntry {
		t.Helper()
		var merged []workitemmodel.RecordHistoryQueryEntry
		for _, id := range recordIDs {
			var cursor string
			for {
				page, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, id, workitemmodel.RecordPageQuery{Limit: 100, Cursor: cursor})
				if err != nil {
					break
				}
				for _, item := range page.Items {
					merged = append(merged, workitemmodel.RecordHistoryQueryEntry{RecordHistoryEntry: item, RecordID: id})
				}
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
		}
		slices.SortFunc(merged, func(a, b workitemmodel.RecordHistoryQueryEntry) int {
			if !a.OccurredAt.Equal(b.OccurredAt) {
				if a.OccurredAt.After(b.OccurredAt) {
					return -1
				}
				return 1
			}
			if a.ID != b.ID {
				return strings.Compare(b.ID, a.ID)
			}
			return strings.Compare(b.RecordID, a.RecordID)
		})
		return merged
	}
	collectMulti := func(actor testworld.Actor, input workitemmodel.RecordHistoryQueryInput) []workitemmodel.RecordHistoryQueryEntry {
		t.Helper()
		var all []workitemmodel.RecordHistoryQueryEntry
		seen := make(map[string]bool)
		cursor := ""
		for {
			q := input
			q.Cursor = cursor
			page, err := world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, q)
			must(t, err)
			for _, item := range page.Items {
				key := item.ID + ":" + item.RecordID
				if seen[key] {
					t.Fatalf("duplicate entry across pages: %s", key)
				}
				seen[key] = true
				all = append(all, item)
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		return all
	}
	marshalEntries := func(entries []workitemmodel.RecordHistoryQueryEntry) []string {
		out := make([]string, len(entries))
		for i, entry := range entries {
			raw, err := json.Marshal(entry)
			must(t, err)
			out[i] = string(raw)
		}
		return out
	}

	unknownID, err := uuid.NewV7()
	must(t, err)
	allIDs := []string{reqA.ID, bugB.ID, hiddenC.ID, unknownID.String()}

	// Exact equality with merged single-item histories for both admin and restricted viewer,
	// including pagination with limit=1 (splits the reqA<->bugB link event across pages!).
	for _, actor := range []testworld.Actor{admin, viewer} {
		want := marshalEntries(collectMergedSingle(actor, []string{reqA.ID, bugB.ID, hiddenC.ID}))
		gotScoped := marshalEntries(collectMulti(actor, workitemmodel.RecordHistoryQueryInput{RecordIDs: allIDs, Limit: 1}))
		if !reflect.DeepEqual(gotScoped, want) {
			t.Fatalf("%s scoped multi-history mismatch:\ngot:  %v\nwant: %v", actor.MemberID, gotScoped, want)
		}
		gotProject := marshalEntries(collectMulti(actor, workitemmodel.RecordHistoryQueryInput{Limit: 2}))
		if !reflect.DeepEqual(gotProject, want) {
			t.Fatalf("%s project-wide multi-history mismatch:\ngot:  %v\nwant: %v", actor.MemberID, gotProject, want)
		}
	}

	// Hidden/unknown recordIds only -> empty result, no error hint.
	onlyHidden, err := world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{
		RecordIDs: []string{hiddenC.ID, unknownID.String()},
	})
	must(t, err)
	if len(onlyHidden.Items) != 0 || onlyHidden.NextCursor != "" {
		t.Fatalf("hidden-only recordIds returned unexpected entries: %+v", onlyHidden)
	}

	// Filter by memberIds and eventTypes.
	byMember := collectMulti(viewer, workitemmodel.RecordHistoryQueryInput{
		MemberIDs:  []string{editor.MemberID},
		EventTypes: []string{"work_item.updated", "work_item.comment_created"},
		Limit:      10,
	})
	if len(byMember) != 2 {
		t.Fatalf("member+eventType filter expected 2 entries, got %+v", byMember)
	}
	for _, item := range byMember {
		if item.Actor.ID != editor.MemberID || (item.Type != "work_item.updated" && item.Type != "work_item.comment_created") {
			t.Fatalf("entry escaped member/eventType filter: %+v", item)
		}
	}

	// Filter by from / to time window.
	futureFrom := time.Now().UTC().Add(time.Hour)
	futureTo := futureFrom.Add(time.Hour)
	emptyWindow, err := world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{
		From: &futureFrom, To: &futureTo,
	})
	must(t, err)
	if len(emptyWindow.Items) != 0 {
		t.Fatalf("future time window returned %+v", emptyWindow.Items)
	}

	// Invalid eventTypes and >366 day window rejected.
	_, err = world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{
		EventTypes: []string{"work_item.followed"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_history_query")
	tooWideFrom := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	tooWideTo := tooWideFrom.Add(367 * 24 * time.Hour)
	_, err = world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{
		From: &tooWideFrom, To: &tooWideTo,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_history_query")

	// Member filter does not reveal hidden follower events or hidden-field-only updates.
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, editor), project.ID, reqA.ID, "", true))
	adminByViewer := collectMulti(viewer, workitemmodel.RecordHistoryQueryInput{
		RecordIDs:  []string{reqA.ID},
		MemberIDs:  []string{admin.MemberID},
		EventTypes: []string{"work_item.updated"},
	})
	if len(adminByViewer) != 0 {
		t.Fatalf("memberIds filter leaked hidden-field-only update: %+v", adminByViewer)
	}
	editorAll := collectMulti(viewer, workitemmodel.RecordHistoryQueryInput{
		RecordIDs: []string{reqA.ID},
		MemberIDs: []string{editor.MemberID},
	})
	for _, item := range editorAll {
		if item.Type == "work_item.followed" || item.Type == "work_item.unfollowed" {
			t.Fatalf("memberIds filter leaked follower event: %+v", item)
		}
	}

	// Equal timestamps paginate cleanly without gaps or duplicates.
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details,occurred_at)
		VALUES ('eq-ts-a',$1,$2,$3,'eq','work_item.updated','work_item',$4,1,'{"titleChanged":true,"fieldIds":[]}','2025-02-01 00:00:00+00'),
		       ('eq-ts-b',$1,$2,$3,'eq','work_item.updated','work_item',$4,1,'{"titleChanged":true,"fieldIds":[]}','2025-02-01 00:00:00+00')`,
		admin.TenantID, project.ID, admin.MemberID, reqA.ID)
	must(t, err)
	eqFrom := time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC)
	eqTo := time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC)
	eqItems := collectMulti(viewer, workitemmodel.RecordHistoryQueryInput{
		RecordIDs: []string{reqA.ID}, From: &eqFrom, To: &eqTo, Limit: 1,
	})
	if len(eqItems) != 2 || eqItems[0].ID != "eq-ts-b" || eqItems[1].ID != "eq-ts-a" {
		t.Fatalf("equal timestamps pagination mismatch: %+v", eqItems)
	}

	// Scan cap of 500 with no visible entries returns a nextCursor and reaches older visible rows.
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details,occurred_at)
		SELECT 'hidden-scan-' || lpad(g::text, 4, '0'), $1, $2, $3, 'scan', 'work_item.updated', 'work_item', $4, 1,
		       '{"titleChanged":true,"fieldIds":[]}'::jsonb,
		       '2099-01-01 00:00:00+00'::timestamptz + g * interval '1 second'
		FROM generate_series(1, 501) AS g`,
		admin.TenantID, project.ID, admin.MemberID, hiddenC.ID)
	must(t, err)
	firstBounded, err := world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{Limit: 10})
	must(t, err)
	if len(firstBounded.Items) != 0 || firstBounded.NextCursor == "" {
		t.Fatalf("500-row scan cap over hidden events did not return empty page with nextCursor: %+v", firstBounded)
	}
	secondBounded, err := world.WorkItems.QueryRecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordHistoryQueryInput{
		Limit: 10, Cursor: firstBounded.NextCursor,
	})
	must(t, err)
	if len(secondBounded.Items) == 0 {
		t.Fatalf("continuing from 500-row scan cap cursor did not reach visible entries: %+v", secondBounded)
	}
}
