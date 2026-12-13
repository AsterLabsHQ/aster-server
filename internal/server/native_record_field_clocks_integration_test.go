package server_test

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordClocksAdvanceOnlyChangedCoordinatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := newSearchAcceptanceProject(t, repo, admin, "字段变化时钟", projectfixture.SampleDefinition())
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "时钟校验", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"original"`)},
	}, "")
	must(t, err)

	type fieldClock struct {
		version   int64
		changedAt time.Time
	}
	readFields := func() map[string]fieldClock {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT field_id,generation,changed_at FROM record_field_clocks
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID, project.ID, record.ID)
		must(t, err)
		defer rows.Close()
		fields := make(map[string]fieldClock)
		for rows.Next() {
			var id string
			var field fieldClock
			must(t, rows.Scan(&id, &field.version, &field.changedAt))
			fields[id] = field
		}
		must(t, rows.Err())
		return fields
	}
	readHeader := func() (int64, sql.NullTime, time.Time) {
		t.Helper()
		var generation int64
		var latest sql.NullTime
		var createdAt time.Time
		must(t, db.QueryRowContext(ctx, `SELECT record_header_generation,record_header_changed_at,created_at FROM records
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, record.ID).Scan(&generation, &latest, &createdAt))
		return generation, latest, createdAt
	}
	fields := readFields()
	header, latest, createdAt := readHeader()
	if header != 1 || latest.Valid || len(fields) != 2 || fields["priority"].version != 1 || fields["evidence"].version != 1 ||
		!fields["priority"].changedAt.Equal(createdAt) || !fields["evidence"].changedAt.Equal(createdAt) {
		t.Fatalf("initial clocks do not match the inserted field coordinates: generation=%d, latest=%v, fields=%v", header, latest, fields)
	}
	untouched := fields["priority"]
	updateEvidence := func(value json.RawMessage) {
		t.Helper()
		record, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, Values: map[string]json.RawMessage{"evidence": value},
		})
		must(t, err)
	}
	updateEvidence(json.RawMessage(`"replacement"`))
	fields = readFields()
	if fields["priority"] != untouched || fields["evidence"].version != 2 || fields["evidence"].changedAt.Before(createdAt) {
		t.Fatalf("one field write changed another coordinate or reused its generation: %v", fields)
	}
	if gen, at, _ := readHeader(); gen != header || at != latest {
		t.Fatalf("field mutation advanced the observable header: %d, %v", gen, at)
	}
	updateEvidence(json.RawMessage(`null`))
	var hasEvidence bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ? 'evidence' FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, record.ID).Scan(&hasEvidence))
	if fields = readFields(); hasEvidence || fields["evidence"].version != 3 || fields["priority"] != untouched {
		t.Fatalf("clearing evidence lost its tombstone or rewrote a sibling: attributes has evidence=%v, clocks=%v", hasEvidence, fields)
	}
	updateEvidence(json.RawMessage(`"original"`))
	fields = readFields()
	if fields["evidence"].version != 4 || fields["priority"] != untouched {
		t.Fatalf("restoring the old value reused an earlier coordinate clock: %v", fields)
	}

	title := "更新公开标题"
	record, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &title})
	must(t, err)
	header, latest, _ = readHeader()
	if header != 2 || !latest.Valid || latest.Time.Before(createdAt) {
		t.Fatalf("visible title did not advance its header clock: %d, %v", header, latest)
	}
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=attributes,revision=revision+1
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, record.ID)
	must(t, err)
	if gen, at, _ := readHeader(); gen != header || at != latest {
		t.Fatalf("an internal revision bump changed the header clock: %d, %v", gen, at)
	}
	if after := readFields(); after["evidence"] != fields["evidence"] || after["priority"] != fields["priority"] {
		t.Fatalf("header and internal revision writes changed stored fields: %v", after)
	}

	_, err = db.ExecContext(ctx, `DELETE FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, record.ID)
	must(t, err)
	if after := readFields(); len(after) != 0 {
		t.Fatalf("purged record retained field clocks: %v", after)
	}
}
