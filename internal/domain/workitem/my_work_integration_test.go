package workitem_test

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestMyWorkAcrossProjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openWorkItemTestDB(t)
	svc := workitem.NewService(platformdb.NewTxManager(db), workitemfixture.RecordWrites())
	execWI(t, db, `INSERT INTO tenants (id, name, slug) VALUES ('org','Org','org')`)
	actor := seedMember(t, db, "org", "worker")
	execWI(t, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ('org','space','Space')`)
	execWI(t, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name)
		VALUES ('org','finance','Finance'), ('org','restricted','Restricted')`)
	execWI(t, db, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id)
		VALUES ('org','finance','worker')`)

	// Identical type and field IDs must never carry grants between projects.
	for _, p := range []struct {
		id, role, typeGroups, fieldGroups, fieldRoles string
	}{
		{"a", "admin", "{restricted}", "{restricted}", "{}"},
		{"b", "editor", "{restricted}", "{}", "{}"},
		{"c", "editor", "{}", "{finance}", "{}"},
		{"d", "editor", "{}", "{}", "{lead}"},
		{"e", "editor", "{}", "{restricted}", "{lead}"},
		{"f", "viewer", "{}", "{restricted}", "{}"},
	} {
		execWI(t, db, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('org',$1,$1,'space')`, p.id)
		execWI(t, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
			VALUES ('org',$1,1,'{}','{}')`, p.id)
		execWI(t, db, `UPDATE projects SET current_config_revision=1 WHERE tenant_id='org' AND id=$1`, p.id)
		execWI(t, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
			VALUES ('org',$1,'worker',$2)`, p.id, p.role)
		execWI(t, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, read_group_ids)
			VALUES ('org',$1,'item','item','Item',$2::text[])`, p.id, p.typeGroups)
		execWI(t, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, read_group_ids, read_role_ids)
			VALUES ('org',$1,'item','cost','cost','Cost','number',$2::text[],$3::text[])`, p.id, p.fieldGroups, p.fieldRoles)
		if p.id == "c" {
			execWI(t, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, formula)
				VALUES ('org',$1,'item','total','total','Total','formula',1,
					'{"resultKind":"number","expression":{"op":"field","fieldId":"cost"}}')`, p.id)
		}
		execWI(t, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
			VALUES ('org',$1,1,'item','default','{"roles":[{"id":"lead","key":"lead","name":"Lead"}]}')`, p.id)
		id := uuid.Must(uuid.NewV7()).String()
		execWI(t, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, config_revision, flow_key, attributes)
			VALUES ('org',$1,$2,'item','Work',1,'default','{"cost":100}')`, p.id, id)
		execWI(t, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id)
			VALUES ('org',$1,$2,'worker')`, p.id, id)
		if p.id == "d" {
			execWI(t, db, `INSERT INTO record_role_assignments (tenant_id, project_id, record_id, role_id, member_id)
				VALUES ('org',$1,$2,'lead','worker')`, p.id, id)
		}
	}

	read := func(limit int, cursor string) workitem.MyWorkPage {
		t.Helper()
		page, err := svc.MyWork(ctx, actor, workitem.MyWorkQuery{Limit: limit, Cursor: cursor})
		mustWI(t, err)
		return page
	}
	check := func(finance bool) []workitem.MyWorkItem {
		t.Helper()
		page := read(4, "")
		if len(page.Items) != 4 || page.NextCursor == "" {
			t.Fatalf("expected four visible items and a continuation, got %+v", page)
		}
		last := read(4, page.NextCursor)
		if len(last.Items) != 1 || last.NextCursor != "" {
			t.Fatalf("expected one remaining item, got %+v", last)
		}
		items := append(page.Items, last.Items...)
		cursor := ""
		for i, projectID := range []string{"a", "c", "d", "e", "f"} {
			item := items[i]
			if item.Project.ID != projectID {
				t.Fatalf("item %d project = %s, want %s", i, item.Project.ID, projectID)
			}
			single := read(1, cursor)
			if len(single.Items) != 1 || !reflect.DeepEqual(item, single.Items[0]) {
				t.Fatalf("project %s disagrees with single-project page: %+v vs %+v", projectID, item, single.Items)
			}
			cursor = single.NextCursor
			if i == 3 && cursor != page.NextCursor {
				t.Fatalf("cursor differs after project %s", projectID)
			}
			record := item.Record
			detail, err := svc.Record(ctx, actor, projectID, record.ID)
			mustWI(t, err)
			if !reflect.DeepEqual(record.Values, detail.Values) || !record.WorkItemRevision.Valid() || record.WorkItemRevision != detail.WorkItemRevision {
				t.Fatalf("project %s disagrees with detail: %+v vs %+v", projectID, record, detail)
			}
			_, cost := record.Values["cost"]
			_, total := record.Values["total"]
			if cost != (projectID == "a" || projectID == "d" || projectID == "c" && finance) || total != (projectID == "c" && finance) {
				t.Fatalf("project %s with finance=%v exposed fields %+v", projectID, finance, record.Values)
			}
		}
		return items
	}
	before := check(true)
	execWI(t, db, `DELETE FROM tenant_permission_group_members WHERE tenant_id='org' AND group_id='finance' AND member_id='worker'`)
	after := check(false)
	for i, item := range after {
		changed := item.Record.WorkItemRevision != before[i].Record.WorkItemRevision
		if changed != (item.Project.ID == "c") {
			t.Fatalf("project %s after revocation: revision changed = %v", item.Project.ID, changed)
		}
	}
}
