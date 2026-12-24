package server_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordChangesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "变更")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[1].Visibility = "participants"
	release := publishViewFixtureTemplate(t, world, admin, space.ID, draft)
	newProject := func(name string) string {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, world, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project.ID
	}
	project, other := newProject("变更"), newProject("另一个项目")
	names := make(map[string]string)
	create := func(kind, name string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name}, "")
		must(t, err)
		names[record.ID] = name
		return record
	}
	changes := func(actor testworld.Actor, cursor string, ids ...string) (string, workitemquery.RecordChangePage) {
		t.Helper()
		page, err := world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, actor), project, workitemquery.RecordChangeInput{Cursor: cursor, RecordIDs: ids})
		must(t, err)
		var order strings.Builder
		for _, item := range page.Items {
			order.WriteString(names[item.ID])
		}
		return order.String(), page
	}
	want := func(step string, actor testworld.Actor, cursor, want string) workitemquery.RecordChangePage {
		t.Helper()
		got, page := changes(actor, cursor)
		if got != want || page.HasMore || page.Cursor == "" || page.ConfigRevision < 1 {
			t.Errorf("%s: the changes of %s are %q of %+v, want %q", step, actor.MemberID, got, page, want)
		}
		return page
	}

	unpublished, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "未发布", SpaceID: space.ID})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET current_config_revision=NULL WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, unpublished.ID)
	must(t, err)
	_, err = world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, admin), unpublished.ID, workitemquery.RecordChangeInput{})
	requireDomainError(t, err, http.StatusConflict, "project_unpublished")

	start := want("no cursor", editor, "", "").Cursor
	bug := create("bug", "a")
	second := create("bug", "b")
	hidden := create("requirement", "f")
	created := want("creation", editor, start, "ab")
	want("creation", admin, start, "abf")
	if again := want("nothing new", editor, created.Cursor, ""); again.Cursor != created.Cursor {
		t.Error("the cursor moved without a change")
	}

	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project, bug.ID, workitemmodel.CreateRecordCommentInput{Body: "看一下"}, "")
	must(t, err)
	commented := want("comment", editor, created.Cursor, "a")
	if commented.Items[0].WorkItemRevision != created.Items[0].WorkItemRevision {
		t.Error("a comment changed the revision of the fields")
	}
	title := "新标题"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project, bug.ID, workitemtx.UpdateRecordTxInput{Revision: bug.Revision, Title: &title})
	must(t, err)
	updated := want("title", editor, commented.Cursor, "a")
	if updated.Items[0].WorkItemRevision == commented.Items[0].WorkItemRevision {
		t.Error("a new title kept the revision")
	}
	want("both changes", editor, start, "ba")

	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project, hidden.ID, workitemmodel.CreateRecordCommentInput{Body: "内部"}, "")
	must(t, err)
	unseen := want("hidden item", editor, updated.Cursor, "")
	want("hidden item", admin, updated.Cursor, "f")

	watched := []string{second.ID, hidden.ID, bug.ID}
	if _, page := changes(editor, unseen.Cursor, watched...); !slices.Equal(page.UnavailableIDs, []string{hidden.ID}) {
		t.Errorf("the editor cannot read %v, want only the hidden item", page.UnavailableIDs)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project, bug.ID, lifecycleFixtureRevision(t, world, admin, project, bug.ID), true)
	must(t, err)
	got, archived := changes(editor, unseen.Cursor, watched...)
	if got != "" || !slices.Equal(archived.UnavailableIDs, []string{hidden.ID, bug.ID}) {
		t.Errorf("after archiving the changes are %q of %+v", got, archived)
	}
	if _, page := changes(admin, "", watched...); !slices.Equal(page.UnavailableIDs, []string{bug.ID}) {
		t.Errorf("the administrator cannot read %v, want only the archived item", page.UnavailableIDs)
	}

	// Many events about one item fill a page, and one item takes one place.
	flood := func(count int) {
		t.Helper()
		_, err := db.ExecContext(ctx, `WITH stream AS (
			UPDATE event_relay_streams SET last_sequence = last_sequence + $4
			WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) RETURNING last_sequence - $4 AS base
		), events AS (
			INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details)
			SELECT gen_random_uuid()::text, $1, $2, $5, 'flood', 'work_item.updated', 'work_item', $3, 1, '{}'::jsonb FROM generate_series(1, $4)
			RETURNING id, event_type, occurred_at
		)
		INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at)
		SELECT $1, 'project', $2, stream.base + row_number() OVER (), events.id, events.event_type, 1, events.occurred_at FROM events CROSS JOIN stream`,
			admin.TenantID, project, second.ID, count, admin.MemberID)
		must(t, err)
	}
	flood(1001)
	got, first := changes(editor, archived.Cursor)
	if got != "b" || !first.HasMore {
		t.Errorf("the first page is %q of %+v", got, first)
	}
	if rest := want("rest", editor, first.Cursor, "b"); rest.Cursor == first.Cursor {
		t.Error("the last page kept the cursor")
	}
	latest := want("flood", editor, "", "").Cursor
	want("current", editor, latest, "")

	flood(20_000)
	want20k, _ := changes(editor, latest)
	if want20k != "b" {
		t.Errorf("a cursor at the limit returned %q", want20k)
	}
	raw := func(sequence int, event string) string {
		return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"p":%q,"s":%d,"e":%q}`, project, sequence, event))
	}
	for name, test := range map[string]struct {
		project, cursor string
		status          int
		code            string
		ids             []string
	}{
		"far behind":       {project, first.Cursor, http.StatusGone, "record_change_cursor_expired", nil},
		"unknown event":    {project, raw(21_000, "another"), http.StatusGone, "record_change_cursor_expired", nil},
		"future":           {project, raw(1_000_000, "another"), http.StatusGone, "record_change_cursor_expired", nil},
		"other project":    {other, latest, http.StatusBadRequest, "invalid_cursor", nil},
		"no event":         {project, raw(3, ""), http.StatusBadRequest, "invalid_cursor", nil},
		"not a cursor":     {project, "next", http.StatusBadRequest, "invalid_cursor", nil},
		"unknown project":  {"missing", "", http.StatusNotFound, "project_not_found", nil},
		"not an item":      {project, "", http.StatusBadRequest, "invalid_record_changes", []string{"b"}},
		"an item repeated": {project, "", http.StatusBadRequest, "invalid_record_changes", []string{second.ID, second.ID}},
	} {
		_, err := world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, editor), test.project, workitemquery.RecordChangeInput{Cursor: test.cursor, RecordIDs: test.ids})
		if public, ok := errs.As(err); !ok || public.Status != test.status || public.Code != test.code {
			t.Errorf("%s: got %v, want %s (%d)", name, err, test.code, test.status)
		}
	}

	handler := memberTestHandler(t, world, editor, api.Config{WorkItemQuery: world.WorkItemQuery})
	for body, status := range map[string]int{
		`{}`:                                http.StatusOK,
		`{"cursor":null}`:                   http.StatusBadRequest,
		`{"recordIds":null}`:                http.StatusBadRequest,
		`{"since":"now"}`:                   http.StatusBadRequest,
		`{"cursor":"` + first.Cursor + `"}`: http.StatusGone,
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project+"/records:changes", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Errorf("the body %s returned HTTP %d %s, want %d", body, response.Code, response.Body, status)
		}
	}
}
