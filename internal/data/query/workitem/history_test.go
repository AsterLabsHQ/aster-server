package workitem_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestQueryRecordHistoryBeforeRead(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "reader")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	reader := queryworkitem.NewProjectReader(nil, nil, nil, nil, nil)
	query := func(subject authz.Subject, input workitemquery.RecordHistoryQueryInput) error {
		_, err := reader.QueryRecordHistory(t.Context(), workitemmodel.Actor{Subject: subject}, "project", input)
		return err
	}
	// Applications must be rejected before the query can reveal validation details.
	invalid := workitemquery.RecordHistoryQueryInput{Limit: -1}
	for _, subject := range []authz.Subject{app, delegated} {
		requireErrStatusCode(t, query(subject, invalid), http.StatusForbidden, "application_operation_forbidden")
	}
	requireErrStatusCode(t, query(member, invalid), http.StatusBadRequest, "invalid_limit")
	if err := query(member, workitemquery.RecordHistoryQueryInput{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("transaction error = %v", err)
	}
}

func TestQueryRecordHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "mh-admin"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "mh-editor"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "mh-viewer"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	itemActor := func(actor testworld.Actor) workitemmodel.Actor {
		t.Helper()
		subject, err := actor.AuthorizationSubject()
		must(err)
		return workitemmodel.Actor{Subject: subject, RequestID: actor.RequestID}
	}
	owner := configmodel.Actor{Subject: itemActor(admin).Subject, RequestID: admin.RequestID}
	space, err := world.Definition.CreateSpace(ctx, owner, "多工作项历史验证")
	must(err)
	for _, member := range []testworld.Actor{editor, viewer} {
		_, err = world.Definition.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "member")
		must(err)
	}
	secretGroup, err := world.Identity.CreateTenantPermissionGroup(ctx, owner.Subject, admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "机密读取组", MemberIDs: []string{admin.MemberID},
	})
	must(err)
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
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: "多工作项动态项目", SpaceID: space.ID}, def)
	must(err)
	_, err = world.Definition.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(err)
	_, err = world.Definition.SetProjectMember(ctx, owner, project.ID, viewer.MemberID, "viewer")
	must(err)

	reqA, err := world.WorkItems.CreateWorkItem(ctx, itemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "req", Title: "需求 A",
		Values: map[string]json.RawMessage{"public_note": json.RawMessage(`"pub-1"`), "secret_note": json.RawMessage(`"sec-1"`)},
	}, "")
	must(err)
	bugB, err := world.WorkItems.CreateWorkItem(ctx, itemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "缺陷 B",
	}, "")
	must(err)
	hiddenC, err := world.WorkItems.CreateWorkItem(ctx, itemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret_item", Title: "机密 C",
	}, "")
	must(err)

	// Only the public update should reach the viewer.
	reqA, err = world.WorkItems.UpdateRecord(ctx, itemActor(admin), project.ID, reqA.ID, workitemtx.UpdateRecordTxInput{
		Revision: reqA.Revision, Values: map[string]json.RawMessage{"secret_note": json.RawMessage(`"sec-2"`)},
	})
	must(err)
	reqA, err = world.WorkItems.UpdateRecord(ctx, itemActor(editor), project.ID, reqA.ID, workitemtx.UpdateRecordTxInput{
		Revision: reqA.Revision, Values: map[string]json.RawMessage{"public_note": json.RawMessage(`"pub-2"`)},
	})
	must(err)
	_, err = world.WorkItems.CreateRecordComment(ctx, itemActor(editor), project.ID, bugB.ID, workitemmodel.CreateRecordCommentInput{Body: "评论 B"}, "")
	must(err)
	_, err = world.WorkItems.CreateLink(ctx, itemActor(admin), project.ID, workitemmodel.Link{SourceID: reqA.ID, TargetID: bugB.ID, RelationID: "req_bug"})
	must(err)
	_, err = world.WorkItems.CreateLink(ctx, itemActor(admin), project.ID, workitemmodel.Link{SourceID: reqA.ID, TargetID: hiddenC.ID, RelationID: "req_secret"})
	must(err)

	collectMergedSingle := func(actor testworld.Actor, recordIDs []string) []workitemquery.RecordHistoryQueryEntry {
		t.Helper()
		var merged []workitemquery.RecordHistoryQueryEntry
		for _, id := range recordIDs {
			var cursor string
			for {
				page, err := world.WorkItems.RecordHistory(ctx, itemActor(actor), project.ID, id, workitemmodel.RecordPageQuery{Limit: 100, Cursor: cursor})
				if err != nil {
					break
				}
				for _, item := range page.Items {
					merged = append(merged, workitemquery.RecordHistoryQueryEntry{RecordHistoryEntry: item, RecordID: id})
				}
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
		}
		slices.SortFunc(merged, func(a, b workitemquery.RecordHistoryQueryEntry) int {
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
	collectMulti := func(actor testworld.Actor, input workitemquery.RecordHistoryQueryInput) []workitemquery.RecordHistoryQueryEntry {
		t.Helper()
		var all []workitemquery.RecordHistoryQueryEntry
		seen := make(map[string]bool)
		cursor := ""
		for {
			q := input
			q.Cursor = cursor
			page, err := world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(actor), project.ID, q)
			must(err)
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
	marshalEntries := func(entries []workitemquery.RecordHistoryQueryEntry) []string {
		out := make([]string, len(entries))
		for i, entry := range entries {
			raw, err := json.Marshal(entry)
			must(err)
			out[i] = string(raw)
		}
		return out
	}

	unknownID, err := uuid.NewV7()
	must(err)
	allIDs := []string{reqA.ID, bugB.ID, hiddenC.ID, unknownID.String()}

	// A one-entry page splits the same link across two pages.
	for _, actor := range []testworld.Actor{admin, viewer} {
		want := marshalEntries(collectMergedSingle(actor, []string{reqA.ID, bugB.ID, hiddenC.ID}))
		gotScoped := marshalEntries(collectMulti(actor, workitemquery.RecordHistoryQueryInput{RecordIDs: allIDs, Limit: 1}))
		if !reflect.DeepEqual(gotScoped, want) {
			t.Fatalf("%s scoped multi-history mismatch:\ngot:  %v\nwant: %v", actor.MemberID, gotScoped, want)
		}
		gotProject := marshalEntries(collectMulti(actor, workitemquery.RecordHistoryQueryInput{Limit: 2}))
		if !reflect.DeepEqual(gotProject, want) {
			t.Fatalf("%s project-wide multi-history mismatch:\ngot:  %v\nwant: %v", actor.MemberID, gotProject, want)
		}
	}

	// Hidden and unknown records must be indistinguishable.
	onlyHidden, err := world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		RecordIDs: []string{hiddenC.ID, unknownID.String()},
	})
	must(err)
	if len(onlyHidden.Items) != 0 || onlyHidden.NextCursor != "" {
		t.Fatalf("hidden-only recordIds returned unexpected entries: %+v", onlyHidden)
	}

	byMember := collectMulti(viewer, workitemquery.RecordHistoryQueryInput{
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

	futureFrom := time.Now().UTC().Add(time.Hour)
	futureTo := futureFrom.Add(time.Hour)
	emptyWindow, err := world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		From: &futureFrom, To: &futureTo,
	})
	must(err)
	if len(emptyWindow.Items) != 0 {
		t.Fatalf("future time window returned %+v", emptyWindow.Items)
	}

	_, err = world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		EventTypes: []string{"work_item.followed"},
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_record_history_query")
	tooWideFrom := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	tooWideTo := tooWideFrom.Add(367 * 24 * time.Hour)
	_, err = world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		From: &tooWideFrom, To: &tooWideTo,
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_record_history_query")

	// Member filter does not reveal hidden follower events or hidden-field-only updates.
	must(world.WorkItems.SetRecordFollower(ctx, itemActor(editor), project.ID, reqA.ID, "", true))
	adminByViewer := collectMulti(viewer, workitemquery.RecordHistoryQueryInput{
		RecordIDs:  []string{reqA.ID},
		MemberIDs:  []string{admin.MemberID},
		EventTypes: []string{"work_item.updated"},
	})
	if len(adminByViewer) != 0 {
		t.Fatalf("memberIds filter leaked hidden-field-only update: %+v", adminByViewer)
	}
	editorAll := collectMulti(viewer, workitemquery.RecordHistoryQueryInput{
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
	must(err)
	eqFrom := time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC)
	eqTo := time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC)
	eqItems := collectMulti(viewer, workitemquery.RecordHistoryQueryInput{
		RecordIDs: []string{reqA.ID}, From: &eqFrom, To: &eqTo, Limit: 1,
	})
	if len(eqItems) != 2 || eqItems[0].ID != "eq-ts-b" || eqItems[1].ID != "eq-ts-a" {
		t.Fatalf("equal timestamps pagination mismatch: %+v", eqItems)
	}

	// An empty scan window must still allow reading older visible events.
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details,occurred_at)
		SELECT 'hidden-scan-' || lpad(g::text, 4, '0'), $1, $2, $3, 'scan', 'work_item.updated', 'work_item', $4, 1,
		       '{"titleChanged":true,"fieldIds":[]}'::jsonb,
		       '2099-01-01 00:00:00+00'::timestamptz + g * interval '1 second'
		FROM generate_series(1, 501) AS g`,
		admin.TenantID, project.ID, admin.MemberID, hiddenC.ID)
	must(err)
	firstBounded, err := world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{Limit: 10})
	must(err)
	if len(firstBounded.Items) != 0 || firstBounded.NextCursor == "" {
		t.Fatalf("500-row scan cap over hidden events did not return empty page with nextCursor: %+v", firstBounded)
	}
	_, err = world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(admin), project.ID, workitemquery.RecordHistoryQueryInput{
		Cursor: firstBounded.NextCursor,
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		Cursor: firstBounded.NextCursor, MemberIDs: []string{editor.MemberID},
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_cursor")
	secondBounded, err := world.WorkItemProjects.QueryRecordHistory(ctx, itemActor(viewer), project.ID, workitemquery.RecordHistoryQueryInput{
		Limit: 5, Cursor: firstBounded.NextCursor,
	})
	must(err)
	if len(secondBounded.Items) == 0 {
		t.Fatalf("continuing from 500-row scan cap cursor did not reach visible entries: %+v", secondBounded)
	}
}
