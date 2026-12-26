package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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
