package workitem_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/workitemkit"
)

func TestToolReadIntersectionOnPostgres(t *testing.T) {
	db := openWorkItemTestDB(t)
	execWI(t, db, `INSERT INTO tenants (id, name, slug) VALUES ('org','Tenant','org')`)
	human := seedMember(t, db, "org", "user")
	execWI(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ('org','robot','agent','Robot')`)
	agent, err := authz.NewMemberSubject("org", "robot")
	mustWI(t, err)
	subject, err := authz.NewAgentDelegatedSubject(agent, human.Subject, "project", "run", 1)
	mustWI(t, err)
	execWI(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ('org','space','Space')`)
	for _, project := range []string{"project", "another"} {
		execWI(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ('org',$1,$1,'space')`, project)
		execWI(t, db, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition)
			VALUES ('org',$1,1,'{}','{}')`, project)
		execWI(t, db, `UPDATE projects SET current_config_revision=1 WHERE id=$1`, project)
		execWI(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
			VALUES ('org',$1,'user','editor'),('org',$1,'robot','viewer')`, project)
		execWI(t, db, `INSERT INTO entity_types (tenant_id,project_id,id,key,name,visibility)
			VALUES ('org',$1,'shot','shot','Shot','participants')`, project)
		execWI(t, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot)
			VALUES ('org',$1,1,'shot','default','{}')`, project)
	}
	execWI(t, db, `INSERT INTO field_defs (tenant_id,project_id,type_id,id,key,name,kind,read_role_ids) VALUES
		('org','project','shot','open','open','Open','text','{}'),
		('org','project','shot','agentOnly','agentOnly','Agent','text','{artist}'),
		('org','project','shot','humanOnly','humanOnly','Human','text','{creator}'),
		('org','project','shot','file','file','File','attachment','{}')`)
	seed := func(project, title string, members ...string) string {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		execWI(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,config_revision,flow_key,attributes)
			VALUES ('org',$1,$2,'shot',$3,1,'default',
			'{"open":"both","agentOnly":"classified","humanOnly":"restricted","file":["fileid"],"retired":"old"}')`,
			project, id, title)
		for _, member := range members {
			execWI(t, db, `INSERT INTO record_role_assignments (tenant_id,project_id,record_id,role_id,member_id)
				VALUES ('org',$1,$2,CASE WHEN $3='robot' THEN 'artist' ELSE 'creator' END,$3)`, project, id, member)
		}
		return id
	}
	first := seed("project", "Shot 1", "robot", "user")
	agentOnly := seed("project", "Shot 2", "robot")
	last := seed("project", "Shot 3", "robot", "user")
	humanOnly := seed("project", "Shot 4", "user")
	cross := seed("another", "Shot 5", "robot", "user")

	svc := &workitem.Service{}
	read := func(in workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		mustWI(t, err)
		defer func() { mustWI(t, tx.Rollback()) }()
		return svc.ReadToolTx(t.Context(), tx, subject, in)
	}
	detail := workitemkit.ToolReadInput{Tool: "record_read", RecordID: first}
	result, err := read(detail)
	mustWI(t, err)
	if result.Record == nil || len(result.Record.Values) != 1 || string(result.Record.Values["open"]) != `"both"` ||
		len(result.Record.WorkItemRevision) != 64 || result.Record.HeaderRevision < 1 {
		t.Fatalf("wrong projection: %+v", result.Record)
	}
	raw, err := json.Marshal(result)
	mustWI(t, err)
	if strings.Contains(string(raw), "HeaderRevision") || strings.Contains(string(raw), "headerRevision") {
		t.Fatalf("internal header clock leaked: %s", raw)
	}
	for _, field := range []string{"agentOnly", "humanOnly", "file", "retired", "missing"} {
		detail.Fields = []string{"open", field}
		rejected, err := read(detail)
		requireWIErr(t, err, http.StatusForbidden, "access_revoked")
		if rejected.Record != nil {
			t.Fatal("partial result on field denial")
		}
	}
	detail.Fields = []string{"open"}
	execWI(t, db, `UPDATE records SET attributes=attributes || '{"agentOnly":"hidden change"}' WHERE id=$1`, first)
	after, err := read(detail)
	mustWI(t, err)
	if after.Record.WorkItemRevision != result.Record.WorkItemRevision {
		t.Fatal("revision leaked a private field change")
	}
	execWI(t, db, `UPDATE records SET attributes=attributes || '{"open":"visible change"}' WHERE id=$1`, first)
	after, err = read(detail)
	mustWI(t, err)
	if after.Record.WorkItemRevision == result.Record.WorkItemRevision {
		t.Fatal("revision ignored a visible field change")
	}
	for _, id := range []string{cross, humanOnly, agentOnly} {
		for _, tool := range []string{"record_read", "comment_read"} {
			_, err := read(workitemkit.ToolReadInput{Tool: tool, RecordID: id, Limit: 2})
			requireWIErr(t, err, http.StatusForbidden, "access_revoked")
		}
	}

	search := workitemkit.ToolReadInput{Tool: "record_search", Query: "sHot", Limit: 1}
	page, err := read(search)
	mustWI(t, err)
	if len(page.Records) != 1 || page.Records[0].RecordID != last || page.NextCursor == "" || page.Records[0].Values != nil {
		t.Fatalf("wrong visible first page: %+v", page)
	}
	search.Cursor = page.NextCursor
	next, err := read(search)
	mustWI(t, err)
	if len(next.Records) != 1 || next.Records[0].RecordID != first || next.NextCursor != "" {
		t.Fatalf("wrong visible final page: %+v", next)
	}
	search.Query = "restricted"
	_, err = read(search)
	requireWIErr(t, err, http.StatusBadRequest, "invalid_cursor")
	search.Cursor = ""
	empty, err := read(search)
	mustWI(t, err)
	if len(empty.Records) != 0 || empty.NextCursor != "" {
		t.Fatal("search matched a private field")
	}

	comments := workitemkit.ToolReadInput{Tool: "comment_read", RecordID: first, Limit: 1}
	empty, err = read(comments)
	mustWI(t, err)
	if len(empty.Comments) != 0 || empty.NextCursor != "" {
		t.Fatal("phantom comment")
	}
	execWI(t, db, `INSERT INTO record_comments (tenant_id,project_id,record_id,body,created_at,deleted_at) VALUES
		('org','project',$1,'older',now()-interval '2s',NULL),
		('org','project',$1,'newer',now()-interval '1s',NULL),
		('org','project',$1,'deleted',now(),now())`, first)
	page, err = read(comments)
	mustWI(t, err)
	if len(page.Comments) != 1 || page.Comments[0].Body != "newer" || page.NextCursor == "" {
		t.Fatalf("wrong first comments page: %+v", page)
	}
	comments.Cursor = page.NextCursor
	next, err = read(comments)
	mustWI(t, err)
	if len(next.Comments) != 1 || next.Comments[0].Body != "older" || next.NextCursor != "" {
		t.Fatalf("wrong final comments page: %+v", next)
	}
	execWI(t, db, `DELETE FROM record_role_assignments WHERE record_id=$1 AND member_id='robot'`, first)
	_, err = read(comments)
	requireWIErr(t, err, http.StatusForbidden, "access_revoked")
}
